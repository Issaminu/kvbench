import java.util.concurrent.atomic.AtomicReference;

/** Makes the calls that one thread has in a run step. */
final class Client<C> implements Runnable, Engine.Visitor {
    /** The prepared collection of one call. The handle is null for a call that uses only the name. */
    record Target<C>(String name, C collection) {}

    private final Engine<C> engine;
    private final Plan.Op[] ops;
    private final Target<C>[] targets;
    private final long[] latencies;
    private final int first;
    private final int last;

    /** Other code can see this field, so the compiler must keep the complete copy of each value. */
    private final AtomicReference<Object> returned = new AtomicReference<>();

    long entries;
    long checksum;
    Throwable error;

    /** The client makes the calls from first up to last. targets and latencies can be null. */
    Client(Engine<C> engine, Plan.Op[] ops, Target<C>[] targets, long[] latencies, int first, int last) {
        this.engine = engine;
        this.ops = ops;
        this.targets = targets;
        this.latencies = latencies;
        this.first = first;
        this.last = last;
    }

    @Override
    public void run() {
        try {
            for (int i = first; i < last; i++) {
                long start = latencies == null ? 0 : System.nanoTime();
                call(ops[i], targets == null ? null : targets[i]);
                if (latencies != null) {
                    latencies[i] = System.nanoTime() - start;
                }
            }
        } catch (Throwable error) {
            this.error = error;
        }
    }

    private void call(Plan.Op op, Target<C> target) {
        C collection = target == null ? engine.main() : target.collection();
        switch (op.kind()) {
            case Plan.GET, Plan.COLLECTION_GET -> {
                byte[] value = engine.get(collection, op.keys()[0]);
                returned.lazySet(value);
                count(op.keys()[0], value);
            }
            case Plan.GET_BATCH -> count(op.keys(), engine.getBatch(collection, op.keys()));
            case Plan.PUT, Plan.PUT_BATCH, Plan.COLLECTION_PUT_BATCH -> engine.put(collection, op.entryKeys(), op.entryValues());
            case Plan.DELETE, Plan.DELETE_BATCH -> engine.delete(op.keys());
            case Plan.TRANSACTION -> count(op.keys(), engine.transaction(op.keys(), op.entryKeys(), op.entryValues()));
            case Plan.SCAN_PREFIX -> engine.scanPrefix(op.keys()[0], this);
            case Plan.SCAN_RANGE -> engine.scanRange(op.keys()[0], op.end(), op.reverse(), op.limit(), this);
            case Plan.SYNC -> engine.sync();
            case Plan.COLLECTION_CREATE, Plan.BUCKET_CREATE -> engine.createCollection(target.name(), op.entryKeys(), op.entryValues());
            case Plan.BUCKET_DELETE -> engine.deleteCollection(target.name());
            case Plan.BUCKET_EXISTS -> entries += engine.collection(target.name()) == null ? 0 : 1;
            default -> throw new IllegalArgumentException("unknown operation kind " + op.kind());
        }
    }

    private void count(byte[][] keys, byte[][] values) {
        returned.lazySet(values);
        for (int i = 0; i < keys.length; i++) {
            count(keys[i], values[i]);
        }
    }

    private void count(byte[] key, byte[] value) {
        entries += value == null ? 0 : 1;
        checksum += digest(key, value);
    }

    @Override
    public void visit(byte[] key, byte[] value) {
        count(key, value);
    }

    /** The function that docs/driver-protocol.md defines. */
    private static long digest(byte[] key, byte[] value) {
        final long prime = 1_099_511_628_211L;
        long digest = addEnds(key.length * prime, key, prime);
        return value == null ? digest : addEnds((digest ^ (value.length + 1L)) * prime, value, prime);
    }

    private static long addEnds(long digest, byte[] bytes, long prime) {
        if (bytes.length == 0) {
            return digest;
        }
        return ((digest ^ (bytes[0] & 0xffL)) * prime ^ (bytes[bytes.length - 1] & 0xffL)) * prime;
    }
}

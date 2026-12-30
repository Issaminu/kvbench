import java.io.IOException;
import java.nio.ByteBuffer;
import java.nio.ByteOrder;
import java.nio.file.Files;
import java.nio.file.Path;
import java.util.Arrays;

/** The plan format of docs/driver-protocol.md. */
final class Plan {
    static final int OPEN = 1, CLOSE = 2, RUN = 3, VERIFY = 4, SNAPSHOT = 5, CRASH = 6;
    static final int DURABLE = 1;
    static final int TIMED = 1, LATENCY = 2, CHECKSUM = 4;

    static final int GET = 1, PUT = 2, DELETE = 3, GET_BATCH = 4, PUT_BATCH = 5, DELETE_BATCH = 6, TRANSACTION = 7;
    static final int SCAN_PREFIX = 8, SCAN_RANGE = 9, SYNC = 10;
    static final int COLLECTION_CREATE = 11, COLLECTION_PUT_BATCH = 12, COLLECTION_GET = 13;
    static final int BUCKET_CREATE = 14, BUCKET_DELETE = 15, BUCKET_EXISTS = 16;
    static final int REVERSE = 1;

    private static final int NO_VALUE = -1;
    private static final byte[] MAGIC = {'K', 'V', 'B', 'P', 'L', 'A', 'N', 1};

    record Step(int kind, int mode, int clients, int flags, int first, int count, long entries, long checksum) {}

    /** One call with its arguments. The keys of a call are its read items, and the entries are its write items. */
    record Op(int kind, byte[][] path, byte[][] keys, byte[] end, byte[][] entryKeys, byte[][] entryValues, int limit, boolean reverse) {}

    private final byte[] file;
    private final ByteBuffer buffer;
    private final int ops;
    private final int items;
    private final int blob;
    final Step[] steps;

    Plan(Path path) throws IOException {
        file = Files.readAllBytes(path);
        buffer = ByteBuffer.wrap(file).order(ByteOrder.LITTLE_ENDIAN);
        if (file.length < 72 || !Arrays.equals(file, 0, 8, MAGIC, 0, 8)) {
            throw new IOException(path + " is not a plan of this version");
        }
        ops = section(1, 32);
        items = section(2, 24);
        blob = section(3, 1);
        int offset = section(0, 40);
        steps = new Step[(int) buffer.getLong(16)];
        for (int i = 0; i < steps.length; i++) {
            ByteBuffer step = buffer.slice(offset + i * 40, 40).order(ByteOrder.LITTLE_ENDIAN);
            steps[i] = new Step(step.getInt(), step.getInt(), step.getInt(), step.getInt(), step.getInt(), step.getInt(), step.getLong(), step.getLong());
        }
    }

    /** Returns the offset of one table. */
    private int section(int number, int size) throws IOException {
        long offset = buffer.getLong(8 + number * 16), count = buffer.getLong(16 + number * 16);
        if (offset < 0 || count < 0 || offset > file.length || count > (file.length - offset) / size) {
            throw new IOException("a plan section is outside the file");
        }
        return (int) offset;
    }

    /** Makes the arguments of all calls of a run step. */
    Op[] ops(Step step) {
        Op[] result = new Op[step.count()];
        for (int i = 0; i < result.length; i++) {
            int offset = ops + (step.first() + i) * 32;
            int item = buffer.getInt(offset + 4);
            int paths = buffer.getInt(offset + 8), reads = buffer.getInt(offset + 12), writes = buffer.getInt(offset + 16);
            int kind = buffer.getInt(offset);
            byte[] end = kind == SCAN_RANGE ? value(item + paths) : null;
            result[i] = new Op(kind, keys(item, paths), keys(item + paths, reads), end, keys(item + paths + reads, writes),
                    values(item + paths + reads, writes), buffer.getInt(offset + 20), (buffer.getInt(offset + 24) & REVERSE) != 0);
        }
        return result;
    }

    byte[] key(int item) {
        int offset = items + item * 24;
        int start = blob + (int) buffer.getLong(offset);
        return Arrays.copyOfRange(file, start, start + buffer.getInt(offset + 16));
    }

    /** Returns null for an item without a value. */
    byte[] value(int item) {
        int offset = items + item * 24;
        int length = buffer.getInt(offset + 20);
        int start = blob + (int) buffer.getLong(offset + 8);
        return length == NO_VALUE ? null : Arrays.copyOfRange(file, start, start + length);
    }

    private byte[][] keys(int first, int count) {
        byte[][] keys = new byte[count][];
        for (int i = 0; i < count; i++) {
            keys[i] = key(first + i);
        }
        return keys;
    }

    private byte[][] values(int first, int count) {
        byte[][] values = new byte[count][];
        for (int i = 0; i < count; i++) {
            values[i] = value(first + i);
        }
        return values;
    }
}

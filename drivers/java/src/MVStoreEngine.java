import java.io.IOException;
import java.nio.file.Files;
import java.nio.file.Path;
import java.util.Arrays;
import org.h2.mvstore.Cursor;
import org.h2.mvstore.MVMap;
import org.h2.mvstore.MVStore;
import org.h2.mvstore.Page;
import org.h2.mvstore.type.ByteArrayDataType;

/**
 * H2 MVStore. Each collection is one map.
 *
 * <p>A commit of MVStore includes the changes of all threads. Thus one lock covers each write with its commit.
 */
final class MVStoreEngine implements Engine<MVMap<byte[], byte[]>> {
    private static final String MAIN = "kvbench";

    private final MVStore store;
    private final Path file;
    private final boolean durable;
    private final MVMap<byte[], byte[]> main;
    private final Object writer = new Object();

    MVStoreEngine(Path dir, boolean durable, Settings settings) {
        this.file = dir.resolve("mvstore.db");
        this.durable = durable;
        this.store = new MVStore.Builder()
                .fileName(file.toString())
                .pageSplitSize(settings.pageBytes())
                .cacheSize((int) (settings.cacheBytes() >> 20))
                // Without these two options, a commit can occur in the middle of a batch.
                .autoCommitDisabled()
                .autoCommitBufferSize(0)
                .open();
        boolean isNew = !store.hasMap(MAIN);
        this.main = open(MAIN);
        if (isNew) {
            commit();
        }
    }

    private MVMap<byte[], byte[]> open(String name) {
        return store.openMap(name, new MVMap.Builder<byte[], byte[]>().keyType(ByteArrayDataType.INSTANCE).valueType(ByteArrayDataType.INSTANCE));
    }

    private void commit() {
        store.commit();
        if (durable) {
            store.sync();
        }
    }

    @Override
    public void close() {
        store.close();
    }

    @Override
    public MVMap<byte[], byte[]> main() {
        return main;
    }

    @Override
    public MVMap<byte[], byte[]> collection(String name) {
        return store.hasMap(name) ? open(name) : null;
    }

    /** MVStore gives its cached array to the caller, and it keeps the arrays that it receives. The other databases copy them. */
    private static byte[] copy(byte[] bytes) {
        return bytes == null ? null : bytes.clone();
    }

    @Override
    public byte[] get(MVMap<byte[], byte[]> map, byte[] key) {
        return copy(map.get(key));
    }

    @Override
    public byte[][] getBatch(MVMap<byte[], byte[]> map, byte[][] keys) {
        // A page never changes, so this root page is a snapshot.
        Page<byte[], byte[]> root = map.getRootPage();
        byte[][] values = new byte[keys.length][];
        for (int i = 0; i < keys.length; i++) {
            values[i] = copy(map.get(root, keys[i]));
        }
        return values;
    }

    private static void putAll(MVMap<byte[], byte[]> map, byte[][] keys, byte[][] values) {
        for (int i = 0; i < keys.length; i++) {
            map.put(copy(keys[i]), copy(values[i]));
        }
    }

    @Override
    public void put(MVMap<byte[], byte[]> map, byte[][] keys, byte[][] values) {
        synchronized (writer) {
            putAll(map, keys, values);
            commit();
        }
    }

    @Override
    public void delete(byte[][] keys) {
        synchronized (writer) {
            for (byte[] key : keys) {
                main.remove(key);
            }
            commit();
        }
    }

    @Override
    public byte[][] transaction(byte[][] readKeys, byte[][] keys, byte[][] values) {
        synchronized (writer) {
            byte[][] result = getBatch(main, readKeys);
            putAll(main, keys, values);
            commit();
            return result;
        }
    }

    @Override
    public void scanPrefix(byte[] prefix, Visitor visitor) {
        Cursor<byte[], byte[]> cursor = main.cursor(prefix);
        while (cursor.hasNext()) {
            byte[] key = cursor.next();
            if (key.length < prefix.length || !Arrays.equals(key, 0, prefix.length, prefix, 0, prefix.length)) {
                return;
            }
            visitor.visit(key, cursor.getValue());
        }
    }

    @Override
    public void scanRange(byte[] start, byte[] end, boolean reverse, int limit, Visitor visitor) {
        // The cursor includes its last key, but a range does not include its end key.
        Cursor<byte[], byte[]> cursor = reverse ? main.cursor(null, start, true) : main.cursor(start, end, false);
        for (int visited = 0; (limit == 0 || visited < limit) && cursor.hasNext(); visited++) {
            byte[] key = cursor.next();
            if (!reverse && end != null && Arrays.equals(key, end)) {
                return;
            }
            visitor.visit(key, cursor.getValue());
        }
    }

    @Override
    public void sync() {
        synchronized (writer) {
            store.sync();
        }
    }

    @Override
    public void createCollection(String name, byte[][] keys, byte[][] values) {
        synchronized (writer) {
            putAll(open(name), keys, values);
            commit();
        }
    }

    @Override
    public void deleteCollection(String name) {
        synchronized (writer) {
            store.removeMap(name);
            commit();
        }
    }

    @Override
    public Sizes sizes() throws IOException {
        return new Sizes(Files.size(file), 0);
    }
}

import java.io.IOException;
import java.nio.file.Path;

/**
 * The interface between the driver and one database. C is a collection handle that a program keeps for many calls.
 *
 * <p>A returned value is a new copy that belongs to the caller. A missing key gives null.
 * The caller can change its keys and values after a write returns.
 */
interface Engine<C> extends AutoCloseable {
    /** The limits that every engine must use. */
    record Settings(int pageBytes, long cacheBytes, long logBytes) {}

    /** Sizes of the database files. Java cannot read the allocated size of a file. */
    record Sizes(long primary, long log) {}

    /** Receives the entries of a scan. */
    interface Visitor {
        void visit(byte[] key, byte[] value);
    }

    /** Opens the database in a directory, or creates it. */
    interface Opener {
        Engine<?> open(Path dir, boolean durable, Settings settings) throws IOException;
    }

    C main();

    /** Returns null if the collection does not exist. */
    C collection(String name);

    byte[] get(C collection, byte[] key);

    byte[][] getBatch(C collection, byte[][] keys);

    void put(C collection, byte[][] keys, byte[][] values);

    void delete(byte[][] keys);

    byte[][] transaction(byte[][] readKeys, byte[][] keys, byte[][] values);

    void scanPrefix(byte[] prefix, Visitor visitor);

    /** The end can be null, and a limit of 0 is no limit. */
    void scanRange(byte[] start, byte[] end, boolean reverse, int limit, Visitor visitor);

    void sync();

    void createCollection(String name, byte[][] keys, byte[][] values);

    void deleteCollection(String name);

    Sizes sizes() throws IOException;

    @Override
    void close();
}

import java.io.IOException;
import java.nio.ByteBuffer;
import java.nio.ByteOrder;
import java.nio.file.Files;
import java.nio.file.Path;
import java.util.HashMap;
import java.util.List;
import java.util.Map;
import java.util.stream.Stream;
import org.h2.mvstore.MVStore;

/**
 * The KVBench driver for engines with a Java API.
 *
 * <p>It replays a plan file on one engine and writes raw measurements. docs/driver-protocol.md defines the protocol.
 */
public final class Main {
    /** A new JVM is slow until it compiles the hot code. This is the shortest time of the warm-up. */
    private static final long WARM_UP_NANOSECONDS = 1_000_000_000;

    private static final List<String> OPTIONS =
            List.of("--engine", "--plan", "--data", "--result", "--latencies", "--page-bytes", "--cache-bytes", "--log-bytes");

    private static final List<String> OPERATIONS = List.of("get", "put", "delete", "get-batch", "put-batch", "delete-batch", "transaction",
            "scan-prefix", "scan-range", "sync", "collection-create", "collection-put-batch", "collection-get", "bucket-create", "bucket-delete",
            "bucket-exists");

    private Main() {}

    public static void main(String[] arguments) {
        try {
            if (arguments.length == 1 && arguments[0].equals("--describe")) {
                describe();
            } else {
                run(parse(arguments));
            }
        } catch (Exception e) {
            System.err.println(e.getMessage() == null ? e : e.getMessage());
            System.exit(1);
        }
    }

    private static void describe() {
        System.out.printf("{\"runtime\": \"Java %s\", \"profiles\": false, \"engines\": [", Runtime.version());
        System.out.printf("{\"name\": \"h2-mvstore\", \"version\": \"%s\", \"operations\": [\"%s\"]}]}%n",
                MVStore.class.getPackage().getImplementationVersion(), String.join("\", \"", OPERATIONS));
    }

    private static Map<String, String> parse(String[] arguments) {
        Map<String, String> options = new HashMap<>();
        for (int i = 0; i < arguments.length; i += 2) {
            if (!OPTIONS.contains(arguments[i]) || i + 1 == arguments.length) {
                throw new IllegalArgumentException("unknown option or missing value: " + arguments[i]);
            }
            options.put(arguments[i], arguments[i + 1]);
        }
        for (String option : OPTIONS) {
            if (!options.containsKey(option)) {
                throw new IllegalArgumentException(option + " is required");
            }
        }
        return options;
    }

    private static void run(Map<String, String> options) throws Exception {
        if (!options.get("--engine").equals("h2-mvstore")) {
            throw new IllegalArgumentException("unknown engine " + options.get("--engine"));
        }
        Engine.Opener opener = MVStoreEngine::new;
        Engine.Settings settings = new Engine.Settings(Integer.parseInt(options.get("--page-bytes")), Long.parseLong(options.get("--cache-bytes")),
                Long.parseLong(options.get("--log-bytes")));
        Plan plan = new Plan(Path.of(options.get("--plan")));
        Path data = Path.of(options.get("--data"));
        warmUp(plan, data, opener, settings);

        Replay replay = new Replay(plan, data, opener, settings);
        replay.run(false);
        if (replay.latencies() != null) {
            ByteBuffer bytes = ByteBuffer.allocate(replay.latencies().length * Long.BYTES).order(ByteOrder.LITTLE_ENDIAN);
            bytes.asLongBuffer().put(replay.latencies());
            Files.write(Path.of(options.get("--latencies")), bytes.array());
        }
        replay.recorder().write(Path.of(options.get("--result")));
    }

    /** Replays the plan on copies of the data directory, so that the measured replay runs compiled code. */
    private static void warmUp(Plan plan, Path data, Engine.Opener opener, Engine.Settings settings) throws Exception {
        long start = System.nanoTime();
        do {
            Path copy = Files.createTempDirectory(data.toAbsolutePath().getParent(), "warm-up-");
            for (Path file : files(data)) {
                Files.copy(file, copy.resolve(file.getFileName()));
            }
            new Replay(plan, copy, opener, settings).run(true);
            for (Path file : files(copy)) {
                Files.delete(file);
            }
            Files.delete(copy);
        } while (System.nanoTime() - start < WARM_UP_NANOSECONDS);
    }

    private static List<Path> files(Path dir) throws IOException {
        try (Stream<Path> files = Files.list(dir)) {
            return files.toList();
        }
    }
}

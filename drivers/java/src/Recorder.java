import java.io.IOException;
import java.nio.file.Files;
import java.nio.file.NoSuchFileException;
import java.nio.file.Path;
import java.util.ArrayList;
import java.util.List;

/** Records the raw measurements of a plan and writes the result file. */
final class Recorder {
    /** The counters and sizes at one moment. A null value is not known. */
    private record Snapshot(Long writeCalls, Long storageWritten, Engine.Sizes sizes) {
        String json(String name) {
            String counters = writeCalls == null ? "" : "\"write-calls\": %d, \"storage-written-B\": %d".formatted(writeCalls, storageWritten);
            String gauges = sizes == null ? "" : "\"primary-B\": %d, \"log-B\": %d".formatted(sizes.primary(), sizes.log());
            return ", \"%s\": {\"counters\": {%s}, \"gauges\": {%s}}".formatted(name, counters, gauges);
        }
    }

    /** A timer that runs. */
    record Timer(Snapshot before, long start) {}

    private final List<String> steps = new ArrayList<>();
    private long peakMemory;

    private static Snapshot take(Engine<?> engine) throws IOException {
        Path io = Path.of("/proc/self/io");
        return new Snapshot(readField(io, "syscw"), readField(io, "write_bytes"), engine == null ? null : engine.sizes());
    }

    /** Finds "name: number" in a file of /proc. Only Linux has these files. */
    private static Long readField(Path path, String name) throws IOException {
        try {
            for (String line : Files.readAllLines(path)) {
                if (line.startsWith(name + ":")) {
                    return Long.valueOf(line.substring(name.length() + 1).strip().split(" ")[0]);
                }
            }
        } catch (NoSuchFileException ignored) {
            // This system is not Linux.
        }
        return null;
    }

    void snapshot(int step, Engine<?> engine) throws IOException {
        steps.add("{\"step\": %d, \"nanoseconds\": 0%s}".formatted(step, take(engine).json("after")));
    }

    /** Returns null if the step is not timed. */
    Timer start(Plan.Step step, Engine<?> engine) throws IOException {
        if ((step.flags() & Plan.TIMED) == 0) {
            return null;
        }
        // Collect the garbage of the earlier steps, so the timed step does not pay for it.
        System.gc();
        Snapshot before = take(engine);
        return new Timer(before, System.nanoTime());
    }

    void stop(int step, Timer timer, Engine<?> engine) throws IOException {
        if (timer == null) {
            return;
        }
        long nanoseconds = System.nanoTime() - timer.start();
        // Read the peak before the checks, because they read the complete database.
        Long peak = readField(Path.of("/proc/self/status"), "VmHWM");
        peakMemory = peak == null ? 0 : peak * 1024;
        steps.add("{\"step\": %d, \"nanoseconds\": %d%s%s}".formatted(step, nanoseconds, timer.before().json("before"), take(engine).json("after")));
    }

    void write(Path path) throws IOException {
        Files.writeString(path, "{\"peak_memory_bytes\": %d, \"steps\": [%s]}\n".formatted(peakMemory, String.join(", ", steps)));
    }
}

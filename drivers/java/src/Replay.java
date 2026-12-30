import java.io.IOException;
import java.nio.charset.StandardCharsets;
import java.nio.file.Path;
import java.util.ArrayList;
import java.util.Arrays;
import java.util.List;
import java.util.concurrent.BrokenBarrierException;
import java.util.concurrent.CyclicBarrier;

/** Replays one plan on one engine. */
final class Replay {
    private final Plan plan;
    private final Path dir;
    private final Engine.Opener opener;
    private final Engine.Settings settings;
    private final Recorder recorder = new Recorder();
    private long[] latencies;
    private Engine<?> engine;

    Replay(Plan plan, Path dir, Engine.Opener opener, Engine.Settings settings) {
        this.plan = plan;
        this.dir = dir;
        this.opener = opener;
        this.settings = settings;
    }

    Recorder recorder() {
        return recorder;
    }

    /** Returns the time of each call, or null if the plan does not ask for it. */
    long[] latencies() {
        return latencies;
    }

    /** Does the steps of the plan and checks their results. A warm-up stops before a crash step. */
    void run(boolean warmUp) throws Exception {
        for (int number = 0; number < plan.steps.length; number++) {
            if (warmUp && plan.steps[number].kind() == Plan.CRASH) {
                break;
            }
            try {
                run(number, plan.steps[number]);
            } catch (Exception e) {
                throw new IllegalStateException("step " + number + ": " + e, e);
            }
        }
        if (engine != null) {
            engine.close();
        }
    }

    private void run(int number, Plan.Step step) throws Exception {
        if (engine == null && step.kind() != Plan.OPEN && step.kind() != Plan.CRASH) {
            throw new IllegalStateException("the database is not open");
        }
        switch (step.kind()) {
            case Plan.OPEN -> {
                Recorder.Timer timer = recorder.start(step, null);
                engine = opener.open(dir, step.mode() == Plan.DURABLE, settings);
                recorder.stop(number, timer, engine);
            }
            case Plan.CLOSE -> {
                Recorder.Timer timer = recorder.start(step, engine);
                engine.close();
                engine = null;
                recorder.stop(number, timer, null);
            }
            case Plan.RUN -> runCalls(number, step, engine);
            case Plan.VERIFY -> verify(step);
            case Plan.SNAPSHOT -> recorder.snapshot(number, engine);
            case Plan.CRASH -> killThisProcess();
            default -> throw new IllegalArgumentException("unknown step kind " + step.kind());
        }
    }

    private <C> void runCalls(int number, Plan.Step step, Engine<C> engine) throws Exception {
        Plan.Op[] ops = plan.ops(step);
        Client.Target<C>[] targets = targets(engine, ops);
        long[] times = (step.flags() & Plan.LATENCY) == 0 ? null : new long[ops.length];
        List<Client<C>> clients = new ArrayList<>();
        for (long i = 0; i < step.clients(); i++) {
            int first = (int) (ops.length * i / step.clients()), last = (int) (ops.length * (i + 1) / step.clients());
            clients.add(new Client<>(engine, ops, targets, times, first, last));
        }
        if (clients.size() == 1) {
            Recorder.Timer timer = recorder.start(step, engine);
            clients.get(0).run();
            recorder.stop(number, timer, engine);
        } else {
            runThreads(number, step, clients);
        }

        long entries = 0, checksum = 0;
        for (Client<C> client : clients) {
            if (client.error != null) {
                throw new IllegalStateException(client.error);
            }
            entries += client.entries;
            checksum += client.checksum;
        }
        if (entries != step.entries()) {
            throw new IllegalStateException("the calls returned " + entries + " entries, want " + step.entries());
        }
        if ((step.flags() & Plan.CHECKSUM) != 0 && checksum != step.checksum()) {
            throw new IllegalStateException("the checksum of the returned entries is %#x, want %#x".formatted(checksum, step.checksum()));
        }
        if (times != null) {
            latencies = times;
        }
    }

    /** The barrier opens when all threads exist, when the timer runs, and when all calls are complete. */
    private void runThreads(int number, Plan.Step step, List<? extends Runnable> clients) throws Exception {
        CyclicBarrier barrier = new CyclicBarrier(clients.size() + 1);
        for (Runnable client : clients) {
            Thread thread = new Thread(() -> {
                await(barrier);
                await(barrier);
                client.run();
                await(barrier);
            });
            // An error of the main thread must stop the process.
            thread.setDaemon(true);
            thread.start();
        }
        await(barrier);
        Recorder.Timer timer = recorder.start(step, engine);
        await(barrier);
        await(barrier);
        recorder.stop(number, timer, engine);
    }

    private static void await(CyclicBarrier barrier) {
        try {
            barrier.await();
        } catch (InterruptedException | BrokenBarrierException e) {
            throw new IllegalStateException(e);
        }
    }

    /** Finds the collections before the timer starts. A program keeps such handles too. */
    private static <C> Client.Target<C>[] targets(Engine<C> engine, Plan.Op[] ops) {
        if (Arrays.stream(ops).allMatch(op -> op.path().length == 0)) {
            return null;
        }
        @SuppressWarnings({"unchecked", "rawtypes"})
        Client.Target<C>[] targets = new Client.Target[ops.length];
        for (int i = 0; i < ops.length; i++) {
            if (ops[i].path().length == 0) {
                targets[i] = new Client.Target<>(null, engine.main());
                continue;
            }
            // The engines of this driver have flat collections, so the name has the complete path.
            StringBuilder name = new StringBuilder("collection");
            for (byte[] part : ops[i].path()) {
                name.append('/').append(new String(part, StandardCharsets.UTF_8));
            }
            boolean needsHandle = ops[i].kind() == Plan.COLLECTION_GET || ops[i].kind() == Plan.COLLECTION_PUT_BATCH;
            C collection = needsHandle ? engine.collection(name.toString()) : null;
            if (needsHandle && collection == null) {
                throw new IllegalStateException("a collection does not exist");
            }
            targets[i] = new Client.Target<>(name.toString(), collection);
        }
        return targets;
    }

    /** Compares every stored entry with the expected content, in key order. */
    private void verify(Plan.Step step) {
        int[] next = {step.first()};
        int last = step.first() + step.count();
        engine.scanRange(new byte[0], null, false, 0, (key, value) -> {
            if (next[0] == last) {
                throw new IllegalStateException("the database has more entries than expected");
            }
            if (!Arrays.equals(key, plan.key(next[0])) || !Arrays.equals(value, plan.value(next[0]))) {
                throw new IllegalStateException("the database has a wrong entry");
            }
            next[0]++;
        });
        if (next[0] != last) {
            throw new IllegalStateException("the database has " + (last - next[0]) + " entries fewer than expected");
        }
    }

    /** Java cannot kill its own process, so a shell does it. */
    private static void killThisProcess() throws IOException, InterruptedException {
        new ProcessBuilder("sh", "-c", "kill -9 " + ProcessHandle.current().pid()).start();
        Thread.sleep(Long.MAX_VALUE);
    }
}

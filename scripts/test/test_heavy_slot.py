"""scripts/heavy_slot.py: machine-wide slots for heavy builds (#10714).

Every run gets a slot directory of its own (PERSONA_HEAVY_SLOT_DIR) and an environment without the caller's
PERSONA_HEAVY_* settings, so a test never waits on, or holds, a real build's slot. The commands are small programs
that write what they see into files; a holder keeps its slot until the test creates a release file.
"""
import contextlib
import importlib.util
import io
import json
import os
from pathlib import Path
import random
import shutil
import signal
import subprocess
import sys
import tempfile
import time
import unittest

ROOT = Path(__file__).resolve().parents[2]
HELPER = ROOT / "scripts/heavy_slot.py"
SPEC = importlib.util.spec_from_file_location("heavy_slot", HELPER)
heavy_slot = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(heavy_slot)

# A command that logs "<name> start <marker>", waits for <release> ("-": no wait; at most 20 s), then logs "<name> end".
HOLDER = """import os, sys, time
log, name, release = sys.argv[1:4]
with open(log, "a") as f:
    f.write(f"{name} start {os.environ.get('PERSONA_HEAVY_SLOT_HELD', '')}".rstrip() + "\\n")
deadline = time.monotonic() + 20
while release != "-" and not os.path.exists(release) and time.monotonic() < deadline:
    time.sleep(0.02)
with open(log, "a") as f:
    f.write(f"{name} end\\n")
"""
# How long the signal tests wait for a step that takes well under a second on an idle machine, and how long their
# command sleeps when no signal comes: ten times the wait, so a TERM that never arrived cannot pass for a slow machine.
SIGNAL_WAIT = 60
UNSIGNALLED_SLEEP = 10 * SIGNAL_WAIT
# A command that writes <ready> once its SIGTERM handler is in place and exits 42 when the TERM comes; without one it
# sleeps UNSIGNALLED_SLEEP seconds and exits 3. The marker path appears as soon as open() creates it, so SIGTERM stays
# blocked while it is written: a handler that runs inside that write can have its SystemExit discarded (#14464). An
# optional <hold> keeps the block active until that file appears, so a regression can prove the signal stays pending.
TERM_CATCHER = f"""import os, signal, sys, time
old_mask = signal.pthread_sigmask(signal.SIG_BLOCK, {{signal.SIGTERM}})
def caught(signum, frame):
    open(sys.argv[2], "w").write("TERM")
    sys.exit(42)
signal.signal(signal.SIGTERM, caught)
open(sys.argv[1], "w").write("ready")
if len(sys.argv) > 3:
    while not os.path.exists(sys.argv[3]):
        time.sleep(0.01)
signal.pthread_sigmask(signal.SIG_SETMASK, old_mask)
time.sleep({UNSIGNALLED_SLEEP})
sys.exit(3)
"""
# The same, for a caller that ignores SIGTERM: the command inherits the ignore and only reports what it got.
TERM_IGNORER = TERM_CATCHER.replace("signal.signal(signal.SIGTERM, caught)",
                                    "assert signal.getsignal(signal.SIGTERM) == signal.SIG_IGN")


# heavy_slot.py with the machine's readings taken from the JSON file $LOAD_READINGS: {"cpu": percent, "memory": GiB
# available, of 100, "gap": seconds between admissions}.
LOAD_DRIVER = f"""import importlib.util, json, os, sys
spec = importlib.util.spec_from_file_location("heavy_slot", {str(HELPER)!r})
heavy_slot = importlib.util.module_from_spec(spec)
spec.loader.exec_module(heavy_slot)
def reading(name):
    with open(os.environ["LOAD_READINGS"]) as source:
        return json.load(source)[name]
heavy_slot.cpu_percent = lambda: reading("cpu")
heavy_slot.memory_gib = lambda: (100, reading("memory"))
heavy_slot.ADMISSION_GAP_SECONDS = reading("gap")
sys.exit(heavy_slot.main(sys.argv[1:]))
"""


def default_signals():
    """The test runner may have been started with TERM or HUP ignored (check-fast's job subshells are), and an ignored
    signal stays ignored in every child: give the helper the dispositions of a command started from a terminal."""
    for number in (signal.SIGTERM, signal.SIGHUP, signal.SIGINT):
        signal.signal(number, signal.SIG_DFL)


def ignore_term():
    default_signals()
    signal.signal(signal.SIGTERM, signal.SIG_IGN)


@unittest.skipIf(heavy_slot.fcntl is None, "heavy build slots need fcntl (not on Windows)")
class HeavySlotTests(unittest.TestCase):
    def setUp(self):
        self.tmp = Path(tempfile.mkdtemp(prefix="heavy-slot-test-"))
        self.addCleanup(shutil.rmtree, self.tmp, True)
        self.slots = self.tmp / "slots"
        self.log = self.tmp / "log.txt"
        self.release = self.tmp / "release"
        (self.tmp / "holder.py").write_text(HOLDER)
        self.env = {key: value for key, value in os.environ.items()
                    if not key.startswith(("PERSONA_HEAVY_SLOT", "PERSONA_GO_TEST_PARTITIONS_MAX"))}
        self.env.update(PERSONA_HEAVY_SLOT_DIR=str(self.slots), PERSONA_HEAVY_SLOTS_GO="1",
                        PERSONA_HEAVY_SLOTS_WEB="1", PERSONA_HEAVY_SLOT_TIMEOUT="45")
        self.helper = HELPER
        self.procs = []
        self.addCleanup(self.stop_all)

    def stop_all(self):
        # Each helper leads a process group of its own (start_new_session), which its command shares: stop both. Only
        # a helper not yet reaped: until then its pid, and so its group's id, cannot belong to another process.
        self.release.touch()
        for proc in self.procs:
            if proc.poll() is None:
                try:
                    os.killpg(proc.pid, signal.SIGKILL)
                except (ProcessLookupError, PermissionError):
                    pass
            proc.communicate()

    def command(self, kind, *command):
        return [sys.executable, str(self.helper), "run", "--kind", kind, "--", *command]

    def holder(self, name, release="-"):
        return [sys.executable, str(self.tmp / "holder.py"), str(self.log), name, release]

    def spawn(self, kind, *command, env=None, preexec_fn=default_signals, **kwargs):
        options = dict(stdin=subprocess.DEVNULL, stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True)
        options.update(kwargs)
        proc = subprocess.Popen(self.command(kind, *command), env={**self.env, **(env or {})}, preexec_fn=preexec_fn,
                                start_new_session=True, **options)
        self.procs.append(proc)
        return proc

    def run_helper(self, kind, *command, env=None, input=""):
        proc = self.spawn(kind, *command, env=env, stdin=subprocess.PIPE)
        out, err = proc.communicate(input, timeout=30)
        return proc.returncode, out, err

    def start_holder(self, kind, name):
        """Start a command that holds a slot of the kind until the release file appears; return once it runs."""
        proc = self.spawn(kind, *self.holder(name, str(self.release)))
        self.wait_for(lambda: f"{name} start" in self.log_text(), f"{name} never started")
        return proc

    def log_text(self):
        return self.log.read_text() if self.log.exists() else ""

    def events(self):
        """The log without the markers: "A start", "A end", ..."""
        return [" ".join(line.split()[:2]) for line in self.log_text().splitlines()]

    def wait_for(self, condition, message, seconds=30):
        deadline = time.monotonic() + seconds
        while not condition():
            for proc in self.procs:
                if proc.poll() not in (None, 0):
                    self.fail(f"{message}: a helper exited {proc.returncode}: {proc.communicate()}")
            self.assertLess(time.monotonic(), deadline, message)
            time.sleep(0.02)

    def test_one_slot_runs_two_commands_of_a_kind_one_after_the_other(self):
        first = self.start_holder("go", "A")
        err = self.tmp / "second.err"
        with err.open("w") as stderr:
            second = self.spawn("go", *self.holder("B"), stderr=stderr)
        # The second one says it waits, and does not start while the first holds the only slot.
        self.wait_for(lambda: "waiting" in err.read_text(), "the second command never waited")
        self.assertEqual("heavy_slot: waiting for a go slot (1 busy, up to 45s)\n", err.read_text())
        self.assertEqual(["A start"], self.events())
        self.release.touch()
        _, first_err = first.communicate(timeout=20)
        second.wait(timeout=20)
        self.assertEqual((0, 0), (first.returncode, second.returncode), (first_err, err.read_text()))
        self.assertEqual(["A start", "A end", "B start", "B end"], self.events())
        self.assertRegex(err.read_text().splitlines()[-1], r"^heavy_slot: got a go slot after \d+s$")
        self.assertEqual("", first_err)  # a free slot runs the command without a word
        # Each command sees the marker that makes a nested call re-entrant: its kind and the holder's pid.
        self.assertIn(f"A start go:{first.pid}", self.log_text())
        self.assertIn(f"B start go:{second.pid}", self.log_text())

    def start_waiter(self, kind, name):
        """Start a command that finds every slot taken; return once it is in the queue."""
        err = self.tmp / f"{name}.err"
        with err.open("w") as stderr:
            proc = self.spawn(kind, *self.holder(name), stderr=stderr)
        self.wait_for(lambda: "waiting" in err.read_text(), f"{name} never waited")
        return proc

    def test_waiters_get_the_slot_in_the_order_they_came(self):
        # Waiters that each retried on their own got it in a random order: 1 in 720 runs of these six was in order.
        self.start_holder("go", "A")
        waiters = [self.start_waiter("go", name) for name in "BCDEFG"]
        self.release.touch()
        for proc in waiters:
            self.assertEqual(0, proc.wait(timeout=20))
        self.assertEqual([f"{name} {event}" for name in "ABCDEFG" for event in ("start", "end")], self.events())
        # Each waiter deleted the tickets before its own; they do not pile up.
        self.assertEqual(1, len(heavy_slot.tickets(self.slots, "go")))

    def test_a_killed_waiter_does_not_hold_up_the_ones_behind_it(self):
        self.start_holder("go", "A")
        waiters = {name: self.start_waiter("go", name) for name in "BCDE"}
        for name in "BD":  # the first in line, and one in the middle
            proc = waiters.pop(name)
            proc.kill()
            self.assertEqual(-signal.SIGKILL, proc.wait(timeout=20))
            self.procs.remove(proc)
            proc.stdout.close()
        self.release.touch()
        for proc in waiters.values():
            self.assertEqual(0, proc.wait(timeout=20))
        self.assertEqual(["A start", "A end", "C start", "C end", "E start", "E end"], self.events())

    def waits_on(self, *waiters):
        """The waiters are still in line after they looked at the slots again a few times."""
        time.sleep(1)
        self.assertEqual([None] * len(waiters), [proc.poll() for proc in waiters])

    def test_a_count_raised_during_the_wait_lets_the_queue_go_in_order(self):
        # The first in line kept the count it started to wait with, and held up everyone who came after the change.
        for limit in ("total", "go"):
            with self.subTest(limit=limit):
                self.log.unlink(missing_ok=True)
                self.release.unlink(missing_ok=True)
                self.env.pop("PERSONA_HEAVY_SLOTS_GO", None)
                self.configure({"go": 9, limit: 1})
                holder = self.start_holder("go", "A")
                waiters = [self.start_waiter("go", name) for name in "BC"]
                self.configure("{")  # caught half-written: the last counts apply, and nobody gives up
                self.waits_on(*waiters)
                self.configure({"go": 9, limit: 2})
                self.assertEqual([0, 0], [proc.wait(timeout=20) for proc in waiters])
                self.assertEqual(["A start", "B start", "B end", "C start", "C end"], self.events())
                self.release.touch()
                self.assertEqual(0, holder.wait(timeout=20))

    def test_a_count_lifted_during_the_wait_ends_it(self):
        del self.env["PERSONA_HEAVY_SLOTS_GO"]
        self.configure({"go": 1})
        self.start_holder("go", "A")
        waiter = self.start_waiter("go", "B")
        self.configure({"go": 0})
        self.assertEqual(0, waiter.wait(timeout=20))
        self.assertEqual(["A start", "B start", "B end"], self.events())

    def test_a_count_lowered_during_the_wait_applies_to_the_next_start(self):
        del self.env["PERSONA_HEAVY_SLOTS_GO"]
        self.configure({"go": 2})
        self.start_holder("go", "A")
        second_release = self.tmp / "second"
        second = self.spawn("go", *self.holder("B", str(second_release)))
        self.wait_for(lambda: "B start" in self.log_text(), "B never started")
        waiter = self.start_waiter("go", "C")
        self.configure({"go": 1})
        self.waits_on(waiter)
        second_release.touch()
        self.assertEqual(0, second.wait(timeout=20))
        self.waits_on(waiter)  # the slot B gave back is above the new count
        self.release.touch()
        self.assertEqual(0, waiter.wait(timeout=20))

    def test_a_variable_still_wins_over_a_count_changed_during_the_wait(self):
        self.configure({"go": 1})  # setUp's PERSONA_HEAVY_SLOTS_GO=1 is this waiter's count, whatever the file says
        self.start_holder("go", "A")
        waiter = self.start_waiter("go", "B")
        self.configure({"go": 5})
        self.waits_on(waiter)
        self.release.touch()
        self.assertEqual(0, waiter.wait(timeout=20))

    def test_count_prints_the_slot_count_in_force(self):
        self.configure({"web": 7, "gradle": 0})
        del self.env["PERSONA_HEAVY_SLOTS_WEB"]
        for kind, want in (("go", "1"), ("web", "7"), ("gradle", "0")):
            done = subprocess.run([sys.executable, str(HELPER), "count", "--kind", kind], env=self.env,
                                  capture_output=True, text=True, timeout=30)
            self.assertEqual((0, want + "\n", ""), (done.returncode, done.stdout, done.stderr))

    def test_a_nested_call_does_not_queue(self):
        # A web waiter is in line while the web slot is free: a new call stays behind it, a nested one takes it.
        self.slots.mkdir()
        _, ticket = heavy_slot.join_queue(self.slots, "web", ["waiter"])
        self.addCleanup(os.close, ticket)
        no_wait = {"PERSONA_HEAVY_SLOT_TIMEOUT": "0"}
        self.assertEqual(124, self.run_helper("web", "true", env=no_wait)[0])
        code, _, err = self.run_helper("go", *self.command("web", *self.holder("B")), env=no_wait)
        self.assertEqual((0, ""), (code, err))
        self.assertRegex(self.log_text(), r"^B start go:\d+,web:\d+\n")

    def test_a_slot_taken_without_a_ticket_still_counts(self):
        # As a version of the script from before the tickets takes it, in another worktree.
        self.slots.mkdir()
        with (self.slots / "go.0.lock").open("w") as slot:
            self.assertTrue(heavy_slot.try_lock(slot.fileno()))
            waiter = self.start_waiter("go", "B")
            self.assertEqual([], self.events())
        self.assertEqual(0, waiter.wait(timeout=20))
        self.assertEqual(["B start", "B end"], self.events())

    def test_commands_of_different_kinds_do_not_wait_for_each_other(self):
        self.start_holder("go", "A")
        code, _, err = self.run_helper("web", *self.holder("B"))
        self.assertEqual((0, ""), (code, err))
        self.assertEqual(["A start", "B start", "B end"], self.events())

    def test_a_nested_call_of_the_same_kind_runs_at_once(self):
        # With one slot, a nested call that waited for its own kind would wait for itself until the timeout.
        nested = self.command("go", sys.executable, "-c", "import os; print(os.environ['PERSONA_HEAVY_SLOT_HELD'])")
        proc = self.spawn("go", *nested)
        out, err = proc.communicate(timeout=10)
        self.assertEqual((0, ""), (proc.returncode, err))
        self.assertEqual(f"go:{proc.pid}\n", out)

    def test_a_nested_call_of_another_kind_never_waits(self):
        # A go holder waiting for a web slot could deadlock with a web holder waiting for a go slot: it runs anyway.
        self.start_holder("web", "A")
        nested = self.command("web", sys.executable, "-c", "print('inner')")
        code, out, err = self.run_helper("go", *nested)
        self.assertEqual((0, "inner\n"), (code, out), err)
        self.assertRegex(err, r"^heavy_slot: no free web slot: running anyway inside the go \(pid \d+\) slot "
                              r"it was called from \(a nested call never waits\)\n$")

    def test_a_nested_call_takes_a_free_slot_of_another_kind(self):
        nested = self.command("web", *self.holder("B", str(self.release)))
        outer = self.spawn("go", *nested)
        self.wait_for(lambda: "B start" in self.log_text(), "the nested command never started")
        self.assertIn(f"B start go:{outer.pid},web:", self.log_text())
        code, _, err = self.run_helper("web", "true", env={"PERSONA_HEAVY_SLOT_TIMEOUT": "0"})
        self.assertEqual(124, code, err)  # the nested call holds the only web slot

    def test_a_marker_whose_holder_exited_counts_for_nothing(self):
        self.start_holder("go", "A")
        gone = subprocess.Popen([sys.executable, "-c", "pass"])
        gone.wait()
        code, _, err = self.run_helper("go", "true", env={"PERSONA_HEAVY_SLOT_HELD": f"go:{gone.pid}",
                                                          "PERSONA_HEAVY_SLOT_TIMEOUT": "0"})
        self.assertEqual(124, code, err)

    def test_a_wait_past_the_timeout_exits_124_without_running_the_command(self):
        self.start_holder("go", "A")
        ran = self.tmp / "ran"
        code, out, err = self.run_helper("go", sys.executable, "-c", f"open({str(ran)!r}, 'w')",
                                         env={"PERSONA_HEAVY_SLOT_TIMEOUT": "1"})
        self.assertEqual((124, ""), (code, out), err)
        self.assertFalse(ran.exists())
        self.assertEqual(["heavy_slot: waiting for a go slot (1 busy, up to 1s)",
                          f"heavy_slot: timed out after 1s waiting for a go slot (1 busy); did not run {sys.executable} "
                          "(PERSONA_HEAVY_SLOT_TIMEOUT sets the wait)"], err.splitlines())

    def test_the_off_switch_execs_the_command_unchanged(self):
        # yes | head: a command started from a shell dies of SIGPIPE quietly; one left with the SIGPIPE Python ignores
        # for itself would print "Broken pipe".
        script = 'echo "pid $$"; echo "held [${PERSONA_HEAVY_SLOT_HELD:-}]"; cat; yes | head -n 1; echo err >&2; exit 7'
        direct = subprocess.run(["sh", "-c", script], env=self.env, input="from stdin\n", capture_output=True,
                                text=True, timeout=30)
        self.assertEqual(["held []", "from stdin", "y"], direct.stdout.splitlines()[1:])
        self.assertEqual(("err\n", 7), (direct.stderr, direct.returncode))
        for switch in ({"PERSONA_HEAVY_SLOTS": "0"}, {"PERSONA_HEAVY_SLOTS_GO": "0"}):
            with self.subTest(switch=switch):
                proc = self.spawn("go", "sh", "-c", script, env=switch, stdin=subprocess.PIPE)
                out, err = proc.communicate("from stdin\n", timeout=30)
                # exec: the command runs as the helper's own process; nothing else differs from running it directly.
                self.assertEqual(f"pid {proc.pid}", out.splitlines()[0])
                self.assertEqual(direct.stdout.splitlines()[1:], out.splitlines()[1:])
                self.assertEqual((direct.stderr, direct.returncode), (err, proc.returncode))
        self.assertFalse(self.slots.exists())  # no slot was taken

    def test_a_command_in_a_slot_keeps_its_stdio_and_signal_actions(self):
        code, out, err = self.run_helper("go", "sh", "-c", "cat; yes | head -n 1; echo err >&2", input="from stdin\n")
        self.assertEqual((0, "from stdin\ny\n", "err\n"), (code, out, err))

    def test_the_command_is_everything_after_the_first_double_dash(self):
        code, out, err = self.run_helper("go", "sh", "-c", 'printf "%s\\n" "$@"', "sh", "--", "-x", "--kind")
        self.assertEqual((0, "--\n-x\n--kind\n", ""), (code, out, err))
        # Without the -- there is no command: a usage error, nothing run.
        done = subprocess.run([sys.executable, str(HELPER), "run", "--kind", "go", "true"], env=self.env,
                              capture_output=True, text=True, timeout=30)
        self.assertEqual(125, done.returncode, done.stderr)

    def test_the_exit_status_is_the_commands(self):
        for code in (0, 1, 3, 124, 255):
            with self.subTest(code=code):
                self.assertEqual(code, self.run_helper("go", "sh", "-c", f"exit {code}")[0])
        # A command killed by a signal: the helper dies by the same signal.
        self.assertEqual(-signal.SIGTERM, self.run_helper("go", "sh", "-c", "kill -TERM $$")[0])
        self.assertEqual(127, self.run_helper("go", "no-such-command-heavy-slot")[0])
        # The only slot is free again after each of them: no wait allowed.
        self.assertEqual(0, self.run_helper("go", "true", env={"PERSONA_HEAVY_SLOT_TIMEOUT": "0"})[0])

    def test_sigterm_to_the_helper_reaches_the_command_and_frees_the_slot(self):
        (self.tmp / "catcher.py").write_text(TERM_CATCHER)
        ready, caught = self.tmp / "ready", self.tmp / "caught"
        proc = self.spawn("go", sys.executable, str(self.tmp / "catcher.py"), str(ready), str(caught))
        self.wait_for(ready.exists, "the command never installed its handler", seconds=SIGNAL_WAIT)
        proc.send_signal(signal.SIGTERM)
        try:
            proc.communicate(timeout=SIGNAL_WAIT)
        except subprocess.TimeoutExpired:
            # The command sleeps ten times as long as this wait unless the TERM reaches it: say which side stalled.
            state = {"helper_poll": proc.poll(), "ready": ready.exists(), "caught": caught.exists()}
            if caught.exists():
                self.fail(f"the command caught the TERM, but the helper had not exited {SIGNAL_WAIT}s later: {state}")
            self.fail(f"the TERM never reached the command: it was still sleeping {SIGNAL_WAIT}s later: {state}")
        self.assertEqual("TERM", caught.read_text())
        self.assertEqual(42, proc.returncode)  # the command's own exit status after it handled the TERM
        self.assertEqual(0, self.run_helper("go", "true", env={"PERSONA_HEAVY_SLOT_TIMEOUT": "0"})[0])

    def test_sigterm_waits_until_the_ready_marker_is_published(self):
        # The marker path exists as soon as open() creates it. Keep SIGTERM blocked after that point and prove the TERM
        # forwarded by the helper stays pending until the command restores its mask, instead of being handled inside the
        # marker's file write (#14464).
        (self.tmp / "catcher.py").write_text(TERM_CATCHER)
        ready, caught, release = self.tmp / "ready", self.tmp / "caught", self.tmp / "release"
        proc = self.spawn("go", sys.executable, str(self.tmp / "catcher.py"), str(ready), str(caught), str(release))
        self.wait_for(ready.exists, "the command never published its ready marker", seconds=SIGNAL_WAIT)
        proc.send_signal(signal.SIGTERM)
        try:
            proc.wait(timeout=0.2)
        except subprocess.TimeoutExpired:
            pass
        else:
            state = {"helper_poll": proc.poll(), "ready": ready.exists(), "caught": caught.exists()}
            self.fail(f"the helper exited while SIGTERM was still blocked: {state}")
        state = {"helper_poll": proc.poll(), "ready": ready.exists(), "caught": caught.exists()}
        self.assertFalse(caught.exists(), f"the command handled SIGTERM before the marker was released: {state}")
        release.touch()
        try:
            proc.communicate(timeout=SIGNAL_WAIT)
        except subprocess.TimeoutExpired:
            state = {"helper_poll": proc.poll(), "ready": ready.exists(), "caught": caught.exists()}
            self.fail(f"the deferred TERM never reached the command: {state}")
        self.assertEqual("TERM", caught.read_text())
        self.assertEqual(42, proc.returncode)
        self.assertEqual(0, self.run_helper("go", "true", env={"PERSONA_HEAVY_SLOT_TIMEOUT": "0"})[0])

    def test_a_signal_the_caller_ignores_stays_ignored(self):
        # check-fast.sh's job subshells ignore TERM, so that a TERM to its process group cannot end a check before the
        # script stops it in order; the helper must not undo that by passing the TERM on.
        (self.tmp / "ignorer.py").write_text(TERM_IGNORER)
        ready, caught = self.tmp / "ready", self.tmp / "caught"
        proc = self.spawn("go", sys.executable, str(self.tmp / "ignorer.py"), str(ready), str(caught),
                          preexec_fn=ignore_term)
        self.wait_for(ready.exists, "the command never started", seconds=SIGNAL_WAIT)
        proc.send_signal(signal.SIGTERM)
        time.sleep(0.3)
        self.assertIsNone(proc.poll())
        self.assertFalse(caught.exists())

    def configure(self, text):
        self.slots.mkdir(exist_ok=True)
        (self.slots / "config.json").write_text(text if isinstance(text, str) else json.dumps(text))

    def lock_is_free(self, name):
        with (self.slots / name).open() as lock:
            return heavy_slot.try_lock(lock.fileno())

    def test_the_total_limits_all_kinds_together(self):
        self.env["PERSONA_HEAVY_SLOTS_TOTAL"] = "1"
        self.start_holder("go", "A")
        for kinds in ({}, {"PERSONA_HEAVY_SLOTS_WEB": "0"}):  # a kind without a limit of its own counts too
            with self.subTest(kinds=kinds):
                code, _, err = self.run_helper("web", *self.holder("B"),
                                               env={"PERSONA_HEAVY_SLOT_TIMEOUT": "0", **kinds})
                self.assertEqual(124, code, err)
                self.assertIn("waiting for a web slot (1 busy across all kinds); did not run", err)
        self.assertEqual(["A start"], self.events())

    def test_a_wait_for_the_total_holds_no_slot_of_the_kind(self):
        self.env["PERSONA_HEAVY_SLOTS_TOTAL"] = "1"
        self.start_holder("go", "A")
        err = self.tmp / "second.err"
        with err.open("w") as stderr:
            second = self.spawn("web", *self.holder("B"), stderr=stderr)
        self.wait_for(lambda: "waiting" in err.read_text(), "the second command never waited")
        # The line check-fast.sh matches keeps its form whichever limit is full.
        self.assertEqual("heavy_slot: waiting for a web slot (1 busy, up to 45s)\n", err.read_text())
        self.wait_for(lambda: self.lock_is_free("web.0.lock"), "the waiter kept its web slot")
        self.assertIsNone(second.poll())
        self.release.touch()
        self.assertEqual(0, second.wait(timeout=20), err.read_text())
        self.assertEqual(["A start", "A end", "B start", "B end"], self.events())

    def test_a_wait_for_the_kind_holds_no_slot_of_the_total(self):
        self.env["PERSONA_HEAVY_SLOTS_TOTAL"] = "2"
        self.start_holder("go", "A")
        err = self.tmp / "second.err"
        with err.open("w") as stderr:
            self.spawn("go", *self.holder("B"), stderr=stderr)
        self.wait_for(lambda: "waiting" in err.read_text(), "the second command never waited")
        # The total's second slot is free for another kind, at once.
        code, _, web_err = self.run_helper("web", *self.holder("C"), env={"PERSONA_HEAVY_SLOT_TIMEOUT": "0"})
        self.assertEqual((0, ""), (code, web_err))
        self.assertEqual(["A start", "C start", "C end"], self.events())

    def test_a_nested_call_never_waits_for_the_total(self):
        self.env["PERSONA_HEAVY_SLOTS_TOTAL"] = "1"
        for kind in ("go", "web"):
            with self.subTest(kind=kind):
                nested = self.command(kind, sys.executable, "-c", "print('inner')")
                self.assertEqual((0, "inner\n", ""), self.run_helper("go", *nested))

    def test_the_config_file_sets_what_the_environment_does_not(self):
        del self.env["PERSONA_HEAVY_SLOTS_GO"]
        self.configure({"total": 3, "go": 2, "web": 5, "gradle": 0, "a_later_field": "ignored"})
        done = subprocess.run([sys.executable, str(HELPER), "status"], capture_output=True, text=True, timeout=30,
                              env={**self.env, "PERSONA_HEAVY_SLOTS_XCODE": "4"})
        self.assertEqual(0, done.returncode, done.stderr)
        self.assertEqual(["total: 0 of 3 busy", "xcode: 0 of 4 busy", "gradle: no limit (its slot count is 0)",
                          "go: 0 of 2 busy", "web: 0 of 1 busy"],  # web: the variable set in setUp wins
                         done.stdout.splitlines()[1:])
        self.configure({"total": 1})
        self.start_holder("go", "A")
        refused = {"PERSONA_HEAVY_SLOT_TIMEOUT": "0"}
        self.assertEqual(124, self.run_helper("web", "true", env=refused)[0])
        self.assertEqual(0, self.run_helper("web", "true", env={**refused, "PERSONA_HEAVY_SLOTS_TOTAL": "0"})[0])

    def test_a_go_slot_passes_the_configured_partition_cap_on(self):
        show = [sys.executable, "-c", "import os; print(os.environ.get('PERSONA_GO_TEST_PARTITIONS_MAX'))"]
        self.assertEqual((0, "None\n", ""), self.run_helper("go", *show))
        self.configure({"go_partitions_max": 3})
        for kind, env, want in (("go", {}, "3"), ("go", {"PERSONA_GO_TEST_PARTITIONS_MAX": ""}, "3"),
                                ("go", {"PERSONA_GO_TEST_PARTITIONS_MAX": "5"}, "5"), ("web", {}, "None")):
            with self.subTest(kind=kind, env=env):
                self.assertEqual((0, want + "\n", ""), self.run_helper(kind, *show, env=env))
        self.configure({"go_partitions_max": 0})
        self.assertEqual((0, "None\n", ""), self.run_helper("go", *show))

    def test_a_bad_config_file_stops_with_a_message(self):
        for text, reason in (("{", "cannot read"), ("[]", "JSON object"), ('{"total": -1}', "total"),
                             ('{"go": "2"}', "go"), ('{"web": 1.5}', "web"), ('{"xcode": true}', "xcode"),
                             ('{"go_partitions_max": null}', "go_partitions_max")):
            with self.subTest(text=text):
                self.configure(text)
                code, _, err = self.run_helper("go", "true")
                self.assertEqual(125, code, err)
                self.assertIn(str(self.slots / "config.json"), err)
                self.assertIn(reason, err)
                # Off means off: the file is not even read.
                self.assertEqual((0, "", ""), self.run_helper("go", "true", env={"PERSONA_HEAVY_SLOTS": "0"}))

    def test_status_names_the_holder(self):
        holder = self.start_holder("go", "A")
        done = subprocess.run([sys.executable, str(HELPER), "status"], env=self.env, capture_output=True, text=True,
                              timeout=30)
        self.assertEqual(0, done.returncode, done.stderr)
        self.assertIn("go: 1 of 1 busy", done.stdout)
        self.assertIn(f"slot 0: pid {holder.pid}, ", done.stdout)
        self.assertIn("web: 0 of 1 busy", done.stdout)
        self.assertNotIn("total", done.stdout)  # no total by default

    def test_status_lists_the_waiters_in_order(self):
        self.start_holder("go", "A")
        first, second = self.start_waiter("go", "B"), self.start_waiter("go", "C")
        done = subprocess.run([sys.executable, str(HELPER), "status"], env=self.env, capture_output=True, text=True,
                              timeout=30)
        self.assertEqual(0, done.returncode, done.stderr)
        self.assertRegex(done.stdout, rf"go: 1 of 1 busy, 2 waiting\n  slot 0: .*\n"
                                      rf"  waiting: pid {first.pid}, \d+s, .* B -\n"
                                      rf"  waiting: pid {second.pid}, \d+s, .* C -\n")

    def test_status_shows_the_total_when_there_is_one(self):
        self.env["PERSONA_HEAVY_SLOTS_TOTAL"] = "2"
        holder = self.start_holder("go", "A")
        done = subprocess.run([sys.executable, str(HELPER), "status"], env=self.env, capture_output=True, text=True,
                              timeout=30)
        self.assertEqual(0, done.returncode, done.stderr)
        self.assertIn(f"total: 1 of 2 busy\n  slot 0: pid {holder.pid}, ", done.stdout)
        self.assertIn("go: 1 of 1 busy", done.stdout)

    def test_bad_settings_stop_with_a_message(self):
        for env, name in (({"PERSONA_HEAVY_SLOTS_GO": "two"}, "PERSONA_HEAVY_SLOTS_GO"),
                          ({"PERSONA_HEAVY_SLOTS_GO": "²"}, "PERSONA_HEAVY_SLOTS_GO"),
                          ({"PERSONA_HEAVY_SLOTS_GO": "٢"}, "PERSONA_HEAVY_SLOTS_GO"),
                          ({"PERSONA_HEAVY_SLOTS_TOTAL": "-1"}, "PERSONA_HEAVY_SLOTS_TOTAL"),
                          ({"PERSONA_HEAVY_SLOTS_TOTAL": "①"}, "PERSONA_HEAVY_SLOTS_TOTAL"),
                          ({"PERSONA_HEAVY_SLOTS": "yes"}, "PERSONA_HEAVY_SLOTS"),
                          ({"PERSONA_HEAVY_SLOT_TIMEOUT": "-1"}, "PERSONA_HEAVY_SLOT_TIMEOUT"),
                          ({"PERSONA_HEAVY_SLOT_TIMEOUT": "inf"}, "PERSONA_HEAVY_SLOT_TIMEOUT"),
                          ({"PERSONA_HEAVY_SLOT_TIMEOUT": "nan"}, "PERSONA_HEAVY_SLOT_TIMEOUT")):
            with self.subTest(env=env):
                code, _, err = self.run_helper("go", "true", env=env)
                self.assertEqual(125, code, err)
                self.assertIn(name, err)
        self.assertEqual(125, self.run_helper("nope", "true")[0])
        bad_count = subprocess.run([sys.executable, str(HELPER), "count", "--kind", "go"],
                                   env={**self.env, "PERSONA_HEAVY_SLOTS_GO": "²"},
                                   capture_output=True, text=True, timeout=30)
        self.assertEqual(125, bad_count.returncode, bad_count.stderr)
        self.assertIn("PERSONA_HEAVY_SLOTS_GO", bad_count.stderr)

    def test_unicode_digits_nonpositive_pids_and_stray_lock_names_fail_closed(self):
        self.start_holder("go", "A")
        # Non-positive PIDs (0 probes caller's process group), out-of-range PIDs, and Unicode digits must not bypass slots or crash.
        for marker in ("go:0", "go:-1", "go:9999999999", "go:99999999999999999999", "go:²", "go:٢", " web:0 , go:0 "):
            with self.subTest(marker=marker):
                code, _, err = self.run_helper("go", "true", env={"PERSONA_HEAVY_SLOT_HELD": marker,
                                                                  "PERSONA_HEAVY_SLOT_TIMEOUT": "0"})
                self.assertEqual(124, code, err)
        # Stray Unicode-digit lock and ticket files in the slot directory must be ignored cleanly.
        (self.slots / "go.².lock").write_text("{}")
        (self.slots / "go.ticket.²").write_text("{}")
        (self.slots / "go.٢.lock").write_text("{}")
        self.assertEqual([0], heavy_slot.numbered(str(self.slots), "go.", ".lock"))
        self.assertEqual(1, len(heavy_slot.running(str(self.slots))["go"]))
        done = subprocess.run([sys.executable, str(HELPER), "status"], env=self.env, capture_output=True, text=True,
                              timeout=30)
        self.assertEqual(0, done.returncode, done.stderr)
        self.assertIn("go: 1 of 1 busy", done.stdout)

    def test_a_go_slot_refreshes_partition_cap_changed_during_the_wait(self):
        del self.env["PERSONA_HEAVY_SLOTS_GO"]
        self.configure({"go": 1, "go_partitions_max": 2})
        holder = self.start_holder("go", "A")
        show = [sys.executable, "-c", "import os; print(os.environ.get('PERSONA_GO_TEST_PARTITIONS_MAX'))"]
        err = self.tmp / "waiter.err"
        with err.open("w") as stderr:
            waiter = self.spawn("go", *show, stderr=stderr)
        self.wait_for(lambda: "waiting" in err.read_text(), "the waiter never queued")
        self.configure({"go": 1, "go_partitions_max": 6})
        self.release.touch()
        out, _ = waiter.communicate(timeout=20)
        self.assertEqual(0, waiter.returncode, err.read_text())
        self.assertEqual("6\n", out)
        self.assertEqual(0, holder.wait(timeout=20))


    def by_load(self, **readings):
        """Admit go and web by load from here on, with these readings; again to change them."""
        self.readings = {"cpu": 10, "memory": 90, "gap": 0, **getattr(self, "readings", {}), **readings}
        self.helper = self.tmp / "by_load.py"
        self.helper.write_text(LOAD_DRIVER)
        path = self.tmp / "readings.json"
        (self.tmp / "readings.new").write_text(json.dumps(self.readings))
        os.replace(self.tmp / "readings.new", path)
        self.env.update(PERSONA_HEAVY_SLOTS_LOAD="1", LOAD_READINGS=str(path))

    def waiting_line(self, name):
        return (self.tmp / f"{name}.err").read_text().splitlines()[0]

    def test_by_load_the_counts_do_not_limit_go_and_web(self):
        self.by_load()
        self.env["PERSONA_HEAVY_SLOTS_TOTAL"] = "1"
        self.start_holder("go", "A")
        for kind, name in (("go", "B"), ("web", "C")):
            self.assertEqual((0, "", ""), self.run_helper(kind, *self.holder(name)))
        self.assertEqual(["A start", "B start", "B end", "C start", "C end"], self.events())

    def test_by_load_a_busy_cpu_holds_the_queue_and_lets_it_go_in_order(self):
        self.by_load()
        self.start_holder("go", "A")
        self.by_load(cpu=90)
        first = self.start_waiter("go", "B")
        self.assertEqual("heavy_slot: waiting for a go slot (1 busy, up to 45s): CPU 90% busy, over the 75% ceiling",
                         self.waiting_line("B"))
        second = self.start_waiter("web", "C")  # one queue for both kinds
        self.assertEqual("heavy_slot: waiting for a web slot (1 busy, up to 45s): earlier calls are in line",
                         self.waiting_line("C"))
        self.assertEqual(["A start"], self.events())
        self.by_load(cpu=60)
        self.assertEqual((0, 0), (first.wait(timeout=20), second.wait(timeout=20)))
        self.assertEqual(["A start", "B start", "C start"], [e for e in self.events() if e.endswith("start")])

    def test_by_load_one_command_starts_on_a_busy_cpu_when_none_runs(self):
        self.by_load(cpu=99)
        self.start_holder("go", "A")
        code, _, err = self.run_helper("go", "true", env={"PERSONA_HEAVY_SLOT_TIMEOUT": "0"})
        self.assertEqual(124, code)
        self.assertIn("(1 busy; CPU 99% busy, over the 75% ceiling); did not run true", err)

    def test_by_load_a_batch_is_no_slower_than_with_the_fixed_count(self):
        # A gap after every start ran a batch of short commands almost one by one.
        self.by_load(cpu=99, gap=60)
        self.env["PERSONA_HEAVY_SLOTS_GO"] = "3"
        for name in "ABC":
            self.start_holder("go", name)
        waiter = self.start_waiter("go", "D")
        self.assertTrue(self.waiting_line("D").endswith(": a heavy build started less than 60s ago"))
        self.assertEqual(["A start", "B start", "C start"], self.events())
        self.release.touch()
        self.assertEqual(0, waiter.wait(timeout=20))
        # Memory still counts below the fixed count.
        self.by_load(memory=20)
        self.assertEqual(124, self.run_helper("go", "true", env={"PERSONA_HEAVY_SLOT_TIMEOUT": "0"})[0])

    def test_by_load_low_memory_holds_even_the_first_command(self):
        self.by_load(memory=20)
        waiter = self.start_waiter("go", "A")
        self.assertEqual("heavy_slot: waiting for a go slot (0 busy, up to 45s): "
                         "20.0 GiB of memory available, under the 25.0 GiB floor", self.waiting_line("A"))
        self.by_load(memory=30)
        self.assertEqual(0, waiter.wait(timeout=20))
        self.by_load(memory=20)
        self.assertEqual(0, self.run_helper("go", "true", env={"PERSONA_HEAVY_SLOTS_LOAD_MEMORY": "15"})[0])

    def test_by_load_the_next_command_waits_for_the_last_ones_load_to_show(self):
        self.by_load(gap=2)
        self.start_holder("go", "A")
        waiter = self.start_waiter("go", "B")
        self.assertTrue(self.waiting_line("B").endswith(": a heavy build started less than 2s ago"))
        started = self.held_since()
        self.assertEqual(0, waiter.wait(timeout=20))
        self.assertGreaterEqual(time.time() - started, 2)
        self.assertEqual(["A start", "B start", "B end"], self.events())

    def held_since(self):
        """When the only running command started, from its slot's record."""
        (record,) = heavy_slot.running(self.slots)["go"]
        return record["since"]

    def test_by_load_a_nested_call_never_waits(self):
        self.by_load()
        inner = self.command("web", *self.holder("B"))
        script = f"import json, os, subprocess, sys; p = os.environ['LOAD_READINGS']; r = json.load(open(p)); " \
                 f"r['memory'] = 1; open(p, 'w').write(json.dumps(r)); sys.exit(subprocess.call({inner!r}))"
        self.assertEqual((0, "", ""), self.run_helper("go", sys.executable, "-c", script))
        self.assertEqual(["B start", "B end"], self.events())

    def test_by_load_a_call_that_counts_slots_still_finds_them(self):
        # Another worktree's older script, or a caller without the setting, looks only at its lowest slots.
        self.by_load()
        self.start_holder("go", "A")
        no_load = {"PERSONA_HEAVY_SLOTS_LOAD": "0", "PERSONA_HEAVY_SLOT_TIMEOUT": "0"}
        code, _, err = self.run_helper("go", "true", env=no_load)
        self.assertEqual((0 if heavy_slot.cores() > 1 else 124), code, err)

    def test_by_load_the_other_kinds_keep_their_counts(self):
        self.by_load(cpu=99, memory=1)
        self.env["PERSONA_HEAVY_SLOTS_GRADLE"] = "1"
        self.start_holder("gradle", "A")
        self.assertEqual(124, self.run_helper("gradle", "true", env={"PERSONA_HEAVY_SLOT_TIMEOUT": "0"})[0])

    def test_status_shows_the_load_and_its_queue(self):
        self.by_load()
        holder = self.start_holder("go", "A")
        self.by_load(cpu=90)
        waiter = self.start_waiter("go", "B")
        done = subprocess.run([sys.executable, str(self.helper), "status"], env=self.env, capture_output=True,
                              text=True, timeout=30)
        self.assertEqual(0, done.returncode, done.stderr)
        lines = done.stdout.splitlines()
        self.assertEqual("load: CPU 90% busy (ceiling 75%), 90.0 GiB of memory available (floor 25.0 GiB)", lines[1])
        self.assertEqual("go and web by load: 1 waiting", lines[2])
        self.assertRegex(lines[3], rf"^  waiting: pid {waiter.pid}, \d+s, .* B -$")
        self.assertIn("go: 1 running", lines)
        self.assertRegex(done.stdout, rf"\n  slot \d+: pid {holder.pid}, ")
        self.assertIn("web: 0 running", lines)

    def test_bad_load_settings_stop_with_a_message(self):
        self.by_load()
        for name, value in (("", "yes"), ("_CPU", "101"), ("_CPU", "high"), ("_CPU", "nan"), ("_CPU", "inf"),
                            ("_MEMORY", "-1"), ("_MEMORY", "nan"), ("_MEMORY", "inf"), ("_MEMORY", "Infinity")):
            with self.subTest(name=name, value=value):
                code, _, err = self.run_helper("go", "true", env={f"PERSONA_HEAVY_SLOTS_LOAD{name}": value})
                self.assertEqual(125, code, err)
                self.assertIn(f"PERSONA_HEAVY_SLOTS_LOAD{name} must be", err)


class MachineLoadTests(unittest.TestCase):
    def setUp(self):
        self.proc = Path(tempfile.mkdtemp(prefix="heavy-slot-proc-"))
        self.addCleanup(shutil.rmtree, self.proc, True)
        self.replace("PROC", str(self.proc))

    def replace(self, name, value):
        self.addCleanup(setattr, heavy_slot, name, getattr(heavy_slot, name))
        setattr(heavy_slot, name, value)

    def test_the_readings_come_from_proc(self):
        (self.proc / "meminfo").write_text("MemTotal:  104857600 kB\nMemFree:  1024 kB\nMemAvailable:  52428800 kB\n")
        self.assertEqual((100, 50), heavy_slot.memory_gib())
        self.assertEqual((75, 25), heavy_slot.load_limits({"PERSONA_HEAVY_SLOTS_LOAD": "1"}))
        self.assertIsNone(heavy_slot.load_limits({}))
        # user nice system idle iowait irq softirq steal guest guest_nice: 60 of the 100 new ticks are busy, the guest
        # ones being part of user.
        (self.proc / "stat").write_text("cpu  100 0 100 1000 50 0 0 0 40 0\ncpu0 1 1 1 1 1 1 1 1 1 1\n")

        class Clock:
            @staticmethod
            def sleep(_seconds):
                (self.proc / "stat").write_text("cpu  130 10 115 1030 60 1 2 2 70 0\n")
        self.replace("time", Clock)
        self.assertAlmostEqual(60, heavy_slot.cpu_percent())

    def test_without_proc_the_counts_apply(self):
        on = {"PERSONA_HEAVY_SLOTS_LOAD": "1"}
        self.assertIsNone(heavy_slot.load_limits(on))
        (self.proc / "meminfo").write_text("MemTotal:  104857600 kB\n")  # a kernel before MemAvailable
        self.assertIsNone(heavy_slot.load_limits(on))

    def test_the_gap_counts_from_the_last_start_of_a_build_that_still_runs(self):
        self.replace("memory_gib", lambda: (100, 90))
        self.replace("cpu_percent", lambda: 10)
        now = time.time()
        for ages, waits in (((), False), ((300, 19), True), ((300, 21), False), ((-5,), False)):
            with self.subTest(ages=ages):
                self.replace("running", lambda _directory: {"go": [{"since": now - age} for age in ages]})
                self.assertEqual(waits, bool(heavy_slot.no_room("unused", "go", {"go": 1, "total": 0}, (75, 25))))

    def test_only_above_the_fixed_counts_do_the_gap_and_the_cpu_matter(self):
        self.replace("memory_gib", lambda: (100, 90))
        self.replace("cpu_percent", lambda: 99)
        for go, web, counts, waits in ((2, 0, {"go": 3, "total": 0}, False), (3, 0, {"go": 3, "total": 0}, True),
                                       (2, 3, {"go": 3, "total": 0}, False), (2, 3, {"go": 3, "total": 5}, True),
                                       (2, 3, {"go": 3, "total": 6}, False), (9, 9, {"go": 0, "total": 0}, False)):
            with self.subTest(go=go, web=web, counts=counts):
                self.replace("running", lambda _directory: {"go": [{}] * go, "web": [{}] * web})
                self.assertEqual(waits, bool(heavy_slot.no_room("unused", "go", counts, (75, 25))))

    def test_no_room_and_status_handle_transiently_unreadable_meminfo(self):
        self.replace("memory_gib", lambda: None)
        reason = heavy_slot.no_room("unused", "go", {"go": 1, "total": 0}, (75, 25))
        self.assertTrue(reason)

        # status() can see load_limits succeed initially, then memory_gib() fail transiently on display.
        calls = iter([(100.0, 80.0), None])
        self.replace("memory_gib", lambda: next(calls))
        self.replace("cpu_percent", lambda: 12.0)
        out = io.StringIO()
        with tempfile.TemporaryDirectory() as slot_directory, contextlib.redirect_stdout(out):
            code = heavy_slot.status({"PERSONA_HEAVY_SLOTS_LOAD": "1", "PERSONA_HEAVY_SLOT_DIR": slot_directory})
        self.assertEqual(0, code)
        self.assertIn("unreadable", out.getvalue())

    def test_acquire_does_not_crash_when_limits_lifted_behind_earlier_ticket(self):
        if heavy_slot.fcntl is None:
            self.skipTest("requires fcntl")
        with tempfile.TemporaryDirectory() as slot_directory:
            (Path(slot_directory) / "config.json").write_text('{"go": 0, "total": 0}\n', encoding="utf-8")
            _, earlier_ticket = heavy_slot.join_queue(slot_directory, "go", ["sleep", "1"])
            try:
                fds, _, busy = heavy_slot.acquire(
                    slot_directory, "go", {}, 0.05, ["echo", "ok"], nested=False, load=None
                )
            finally:
                os.close(earlier_ticket)
        self.assertIsNone(fds)
        self.assertTrue(busy)

    def test_locked_by_non_object_json_corrupt_since_and_unreadable_proc_stat(self):
        if heavy_slot.fcntl is None:
            self.skipTest("requires fcntl")
        with tempfile.TemporaryDirectory() as slot_directory:
            # 1) Non-dict JSON in an actively locked ticket/slot must still report as locked ({}), never None.
            for idx, payload in enumerate(("null", "[1, 2]", "123", "true", "{broken")):
                path = os.path.join(slot_directory, f"go.ticket.{idx + 1}")
                fd = os.open(path, os.O_RDWR | os.O_CREAT, 0o600)
                try:
                    heavy_slot.fcntl.flock(fd, heavy_slot.fcntl.LOCK_EX)
                    os.pwrite(fd, payload.encode(), 0)
                    rec = heavy_slot.locked_by(path)
                    self.assertEqual({}, rec, f"locked file with {payload!r} must return {{}}, not {rec!r}")
                    # first_in_line must respect the live lock and must NOT unlink the waiter's ticket.
                    self.assertFalse(heavy_slot.first_in_line(slot_directory, "go", idx + 2))
                    self.assertTrue(os.path.exists(path))
                finally:
                    os.close(fd)

            # End-to-end locked file containing a 310-digit integer JSON timestamp must not crash status/no_room.
            huge_path = os.path.join(slot_directory, "go.9.lock")
            fd = os.open(huge_path, os.O_RDWR | os.O_CREAT, 0o600)
            try:
                heavy_slot.fcntl.flock(fd, heavy_slot.fcntl.LOCK_EX)
                os.pwrite(fd, f'{{"pid": 42, "since": {10**309}, "command": "go test"}}'.encode(), 0)
                self.assertEqual(["  slot 9: pid 42, ?, go test"], heavy_slot.locked_lines([("slot 9", huge_path)]))
                self.replace("memory_gib", lambda: (100.0, 90.0))
                self.replace("cpu_percent", lambda: 10.0)
                self.assertIsNone(heavy_slot.no_room(slot_directory, "go", {"go": 1, "total": 0}, (75, 25)))
            finally:
                os.close(fd)

            # 2) Corrupt, boolean, non-finite, or float-overflowing "since" in lock records must not crash no_room() or locked_lines().
            for bad_since in ("bad", True, False, None, float("nan"), float("inf"), float("-inf"), 10**309, -(10**309)):
                self.replace("memory_gib", lambda: (100.0, 90.0))
                self.replace("cpu_percent", lambda: 10.0)
                self.replace("running", lambda _d, s=bad_since: {"go": [{"since": s}]})
                self.assertIsNone(heavy_slot.no_room("unused", "go", {"go": 1, "total": 0}, (75, 25)))

            # locked_lines with non-finite, bool, or float-overflowing since must fall back to "?" without raising.
            path = os.path.join(slot_directory, "go.0.lock")
            for bad_since in ("bad", True, float("nan"), float("inf"), 10**309, -(10**309)):
                self.replace("locked_by", lambda _p, s=bad_since: {"pid": 42, "since": s, "command": "go test"})
                lines = heavy_slot.locked_lines([("slot 0", path)])
                self.assertEqual(["  slot 0: pid 42, ?, go test"], lines)

        # 3) Transiently missing or truncated /proc/stat must degrade cleanly in cpu_percent, no_room, and status.
    def test_unreadable_or_truncated_proc_stat_degrades_cleanly(self):
        real_time = time.time

        class NoSleepClock:
            @staticmethod
            def sleep(_seconds):
                pass

            @staticmethod
            def time():
                return real_time()

        self.replace("time", NoSleepClock)
        for stat_content in (None, "", "other 1 2 3 4 5\n", "cpu 1 2 3\n", "cpu a b c d e f\n"):
            stat_path = self.proc / "stat"
            if stat_content is None:
                stat_path.unlink(missing_ok=True)
            else:
                stat_path.write_text(stat_content)
            self.assertIsNone(heavy_slot.cpu_percent(), f"unexpected value for {stat_content!r}")

        # Also verify transient disappearance between first and second sample in cpu_percent().
        (self.proc / "stat").write_text("cpu  100 0 100 1000 50 0 0 0 40 0\n")

        class VanishOnSleepClock:
            @staticmethod
            def sleep(_seconds):
                (self.proc / "stat").unlink(missing_ok=True)

            @staticmethod
            def time():
                return real_time()

        self.replace("time", VanishOnSleepClock)
        self.assertIsNone(heavy_slot.cpu_percent())

        self.replace("memory_gib", lambda: (100.0, 90.0))
        self.replace("running", lambda _d: {"go": [{"since": 0}]})
        self.replace("cpu_percent", lambda: None)
        reason = heavy_slot.no_room("unused", "go", {"go": 1, "total": 0}, (75, 25))
        self.assertEqual("CPU usage could not be read", reason)

        out = io.StringIO()
        with tempfile.TemporaryDirectory() as slot_directory, contextlib.redirect_stdout(out):
            code = heavy_slot.status({"PERSONA_HEAVY_SLOTS_LOAD": "1", "PERSONA_HEAVY_SLOT_DIR": slot_directory})
        self.assertEqual(0, code)
        self.assertIn("CPU usage unreadable", out.getvalue())

    def test_with_held_trims_whitespace_and_replaces_same_kind_and_seeded_invariants(self):
        # Explicit whitespace deduplication check.
        updated = heavy_slot.with_held({"PERSONA_HEAVY_SLOT_HELD": " web:123 , go:999 , xcode:456 "}, "go")
        self.assertEqual(f"web:123,xcode:456,go:{os.getpid()}", updated["PERSONA_HEAVY_SLOT_HELD"])
        self.assertEqual(f"go:{os.getpid()}", heavy_slot.with_held({"PERSONA_HEAVY_SLOT_HELD": " , go:1 , "}, "go")["PERSONA_HEAVY_SLOT_HELD"])
        self.assertFalse(heavy_slot.alive(0))
        self.assertFalse(heavy_slot.alive(-1))
        self.assertFalse(heavy_slot.alive(9999999999))
        self.assertFalse(heavy_slot.alive(10**40))

        # Seeded fuzzing of held_kinds/with_held/slot_count across 100 seeds.
        tokens = ["go:0", "go:-5", "go:9999999999", "go:²", "go:٢", f"go:{os.getpid()}", " web:99999999 ", "  xcode:0  ", "", "   ", "bad"]
        for seed in range(1, 101):
            rng = random.Random(seed)
            raw_held = ",".join(rng.choices(tokens, k=rng.randint(0, 6)))
            held = heavy_slot.held_kinds({"PERSONA_HEAVY_SLOT_HELD": raw_held})
            for k, pid in held.items():
                self.assertIn(k, heavy_slot.CORES_PER_SLOT)
                self.assertGreater(pid, 0)
            kind = rng.choice(tuple(heavy_slot.CORES_PER_SLOT))
            res = heavy_slot.with_held({"PERSONA_HEAVY_SLOT_HELD": raw_held}, kind)["PERSONA_HEAVY_SLOT_HELD"]
            parts = res.split(",")
            self.assertTrue(all(p == p.strip() and p for p in parts), f"seed={seed}: unstripped/empty item in {res!r}")
            same_kind = [p for p in parts if p.startswith(kind + ":")]
            self.assertEqual([f"{kind}:{os.getpid()}"], same_kind, f"seed={seed}: duplicate/wrong entry in {res!r}")

            raw_count = rng.choice(["0", "1", "12", "", "  3 ", "²", "①", "٢", "-1", "abc", "1.5"])
            if raw_count.strip() in ("", "0", "1", "12", "3"):
                val = heavy_slot.slot_count(kind, {f"PERSONA_HEAVY_SLOTS_{kind.upper()}": raw_count}, {})
                self.assertGreaterEqual(val, 0)
            else:
                with self.assertRaises(heavy_slot.SettingError):
                    heavy_slot.slot_count(kind, {f"PERSONA_HEAVY_SLOTS_{kind.upper()}": raw_count}, {})


class HeavySlotDefaultsTests(unittest.TestCase):
    def test_default_counts_follow_the_cores(self):
        self.assertEqual({"xcode": 2, "gradle": 2, "go": 3, "web": 3},
                         {kind: heavy_slot.default_count(kind, 14) for kind in heavy_slot.CORES_PER_SLOT})
        self.assertEqual({1}, {heavy_slot.default_count(kind, 1) for kind in heavy_slot.CORES_PER_SLOT})

    def test_the_default_directory_is_a_per_user_cache(self):
        home = os.path.expanduser("~")
        path = heavy_slot.slot_dir({"XDG_CACHE_HOME": "/cache"})
        if sys.platform == "darwin":
            self.assertEqual(os.path.join(home, "Library", "Caches", "persona", "slots"), path)
        else:
            self.assertEqual(os.path.join("/cache", "persona", "slots"), path)
            self.assertEqual(os.path.join(home, ".cache", "persona", "slots"), heavy_slot.slot_dir({}))
        self.assertEqual("/elsewhere", heavy_slot.slot_dir({"PERSONA_HEAVY_SLOT_DIR": "/elsewhere"}))

    def test_without_fcntl_it_runs_the_command_unwrapped_with_a_note(self):
        saved = heavy_slot.fcntl
        heavy_slot.fcntl = None
        self.addCleanup(setattr, heavy_slot, "fcntl", saved)
        err = io.StringIO()
        with contextlib.redirect_stderr(err):
            code = heavy_slot.run("go", [sys.executable, "-c", "raise SystemExit(5)"], env={})
        self.assertEqual(5, code)
        self.assertEqual("heavy_slot: this platform has no fcntl (Windows): running without a slot\n", err.getvalue())


# The scripts whose run takes a slot, as a CI lane or a watcher step would name them.
WRAPPED = ("heavy_slot.py", "app/sim.sh", "app/android.sh", "check-fast.sh", "scripts/sim.sh", "scripts/android.sh",
           "test-server.sh")
# The files where a CI lane's or a watcher's steps live: CI, the watchers' scripts and example configs, and the skills
# that run them (their scripts and the SKILL.md an Agent follows); the lanes they call are the CI scripts. Patterns as
# Path.glob reads them: * stays in one directory, **/ crosses any number.
CALLER_GROUPS = {
    "CI": (".github/workflows/*.yml", "scripts/ci/*.sh", "scripts/ci/*.py"),
    "the operations scripts, the PR and main watchers among them": (
        "scripts/operations/*.py", "scripts/operations/*watch*.json", "scripts/operations/*watch*.service"),
    "the PR watcher's skill": (".claude/skills/pr-review-merge-loop/**/*",),
    "the main watcher's skill": (".claude/skills/main-verify-fix-loop/**/*",),
}


def tracked_text(root, patterns):
    """([(path, text)], [path]): each file git tracks under root that matches one of the patterns, test_* files left
    out, read as UTF-8, and the ones that are not UTF-8 text. A file git does not track (a build output, a local note
    in a skill folder) is not read (#11250). Outside a git checkout (an exported tree), every matching file is."""
    try:
        listed = subprocess.run(["git", "-C", str(root), "ls-files", "-z", "--", *(":(glob)" + p for p in patterns)],
                                capture_output=True, check=True, timeout=60).stdout
        names = sorted({os.fsdecode(name) for name in listed.split(b"\0") if name})
    except (OSError, subprocess.SubprocessError):
        names = sorted({path.relative_to(root).as_posix() for pattern in patterns for path in root.glob(pattern)})
    texts, skipped = [], []
    for name in names:
        path = root / name
        if path.name.startswith("test_") or not path.is_file():
            continue
        try:
            texts.append((name, path.read_text(encoding="utf-8")))
        except UnicodeDecodeError:
            skipped.append(name)
    return texts, skipped


class HeavySlotCallersTests(unittest.TestCase):
    def test_ci_and_the_pr_watcher_take_no_slot(self):
        # A hosted runner runs one job, so a slot there would only make that job's own steps wait for each other, and
        # the PR and main watchers' checks must not queue behind local builds: a lane or a watcher step that runs a
        # script that takes a slot sets PERSONA_HEAVY_SLOTS=0 (docs/operations/testing.md "Heavy build slots").
        callers = []
        for group, patterns in CALLER_GROUPS.items():
            texts, skipped = tracked_text(ROOT, patterns)
            # A moved directory must not leave its group scanning nothing.
            self.assertTrue(texts or skipped, f"no files for {group}: {patterns}")
            for name in skipped:
                print(f"test_heavy_slot: {name} is not UTF-8 text, not read", file=sys.stderr)
            callers += [name for name, text in texts
                        if any(script in text for script in WRAPPED) and "PERSONA_HEAVY_SLOTS" not in text]
        self.assertEqual([], callers)

    def test_only_tracked_text_files_are_read(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            subprocess.run(["git", "init", "-q", str(root)], check=True, timeout=60)
            (root / "scripts/ci/nested").mkdir(parents=True)
            (root / "scripts/ci/lane.sh").write_text("scripts/app/android.sh test\n")
            (root / "scripts/ci/picture.sh").write_bytes(b"\xff\xd8\xff not text")
            (root / "scripts/ci/test_lane.sh").write_text("scripts/app/android.sh test\n")
            (root / "scripts/ci/nested/deeper.sh").write_text("scripts/app/android.sh test\n")
            subprocess.run(["git", "-C", str(root), "add", "-A"], check=True, timeout=60)
            (root / "scripts/ci/stray.sh").write_bytes(b"\xff untracked")
            texts, skipped = tracked_text(root, ("scripts/ci/*.sh",))
        self.assertEqual([("scripts/ci/lane.sh", "scripts/app/android.sh test\n")], texts)
        self.assertEqual(["scripts/ci/picture.sh"], skipped)


if __name__ == "__main__":
    unittest.main()

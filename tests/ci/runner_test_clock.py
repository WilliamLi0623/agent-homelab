"""Clocks for private runner fixtures, never imported by deployment code.

Scheduling watchdogs use the real time module. Safety decisions use these
clocks, so CPU starvation/fsync latency cannot silently age synthetic evidence.
"""
import time


class Clock:
    def __init__(self, read_ns, sleep=time.sleep):
        self.monotonic_ns = read_ns
        self.sleep = sleep

    def monotonic(self):
        return self.monotonic_ns() / 1_000_000_000

    def time(self):
        raise AssertionError('wall clock consulted')


def script_clock(body, anchor, path, *, advance_retry='False'):
    """Inject a private clock into a scratch script, keeping real durable I/O.

    A witness reader advances its local retry clock on requested sleeps; daemon
    cadence remains real and only the parent advances shared freshness time.
    Admission lock tests instead advance the shared clock at flock handshakes.
    """
    assert body.count(anchor) == 1, anchor
    fixture = f'''_host_time = time
class FixtureClock:
    elapsed_ns = 0

    def monotonic_ns(self):
        return int(Path({str(path)!r}).read_text()) + self.elapsed_ns

    def monotonic(self):
        return self.monotonic_ns() / 1_000_000_000

    def sleep(self, seconds):
        if {advance_retry}:
            self.elapsed_ns += round(seconds * 1_000_000_000)
        else:
            _host_time.sleep(seconds)

    def time(self):
        raise AssertionError('wall clock consulted')

time = FixtureClock()
'''
    return body.replace(anchor, fixture + '\n' + anchor)


def set_time(path, now):
    temporary = path.with_suffix('.next')
    temporary.write_text(str(now))
    temporary.replace(path)

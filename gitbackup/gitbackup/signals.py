from os import WNOHANG, getpid, waitpid
from signal import SIGCHLD, SIGINT, SIGTERM, signal
from threading import Event
from types import FrameType

_should_run = True
_exit_event = Event()

def stop() -> None:
    global _should_run
    _should_run = False
    _exit_event.set()
    print("Stop sequence initiated", flush=True)

def safe_sleep(seconds: float) -> None:
    _exit_event.wait(seconds)

def should_run() -> bool:
    return _should_run

def _sighdlr(signum: int, frame: FrameType | None) -> None:
    print("Caught signal, stopping...", flush=True)
    stop()

def _sigchld(signum: int, frame: FrameType | None) -> None:
    waitpid(-1, WNOHANG)

def register_signals() -> None:
    signal(SIGINT, _sighdlr)
    signal(SIGTERM, _sighdlr)

    if getpid() == 1:
        print("We are init, register SIGCHLD...", flush=True)
        signal(SIGCHLD, _sigchld)

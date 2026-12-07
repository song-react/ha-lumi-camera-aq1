"""Publish the authorized G1 media session on the HAOS loopback interface."""

import contextlib
import fcntl
import os
from pathlib import Path
import platform
import resource
import signal
import socket
import stat
import subprocess
import tempfile
import threading
import time


APP = Path("/opt/g1")
X86_ROOT = APP / "amd64"
SESSION = Path("/data/relay.json")
SDK_DIR = Path("/data/sdk")
RTSP_HOST = "127.0.0.1"
RTSP_PORT = 28556
RTSP_SOURCE = f"rtsp://{RTSP_HOST}:{RTSP_PORT}/g1"
MEDIA_UID = 65534
MEDIA_GID = 65534
FIRST_FRAME_TIMEOUT = 90
AUDIO_STARTUP_TIMEOUT = 35
VIDEO_IDLE_TIMEOUT = 30
STOP = threading.Event()


class RelayError(Exception):
    """A relay failure described without input or subprocess output."""


def request_stop(_signum, _frame):
    STOP.set()


def log(message):
    print(f"G1 relay | {message}", flush=True)


def terminate_process(process):
    if process.poll() is None:
        with contextlib.suppress(ProcessLookupError):
            os.killpg(process.pid, signal.SIGINT)
        try:
            process.wait(timeout=3)
        except subprocess.TimeoutExpired:
            with contextlib.suppress(ProcessLookupError):
                os.killpg(process.pid, signal.SIGKILL)
            process.wait()
    if process.stdout is not None:
        process.stdout.close()


def start_process(stack, *args, **kwargs):
    process = subprocess.Popen(
        args,
        close_fds=True,
        start_new_session=True,
        stderr=subprocess.DEVNULL,
        **kwargs,
    )
    stack.callback(terminate_process, process)
    return process


def private_session():
    fd = os.open(SESSION, os.O_RDONLY | os.O_CLOEXEC | os.O_NOFOLLOW | os.O_NONBLOCK)
    with contextlib.ExitStack() as stack:
        stack.callback(os.close, fd)
        info = os.fstat(fd)
        if (
            not stat.S_ISREG(info.st_mode)
            or info.st_mode & 0o077
            or info.st_uid == MEDIA_UID
        ):
            raise RelayError("HA session must be a regular private file")
        session = os.fdopen(fd, "rb")
        stack.pop_all()
        return session


def sdk_ready():
    paths = (SDK_DIR.parent, SDK_DIR, SDK_DIR / "libIOTCAPIs.so", SDK_DIR / "libAVAPIs.so", SDK_DIR / "LICENSE")
    for path in paths:
        try:
            info = path.lstat()
        except FileNotFoundError:
            return False
        directory = path in (SDK_DIR.parent, SDK_DIR)
        expected_type = stat.S_ISDIR if directory else stat.S_ISREG
        required_access = 0o001 if directory else 0o004
        if (
            not expected_type(info.st_mode)
            or info.st_uid != 0
            or info.st_mode & 0o022
            or not info.st_mode & required_access
        ):
            return False
    return True


def audio_pipe(stack):
    read_fd, write_fd = os.pipe()
    reader = stack.enter_context(os.fdopen(read_fd, "rb", buffering=0))
    writer = stack.enter_context(os.fdopen(write_fd, "wb", buffering=0))
    # Popen maps video and progress onto its standard descriptors.
    ends = []
    for endpoint in (reader, writer):
        if endpoint.fileno() < 3:
            fd = fcntl.fcntl(endpoint.fileno(), fcntl.F_DUPFD_CLOEXEC, 3)
            replacement = stack.enter_context(os.fdopen(fd, endpoint.mode, buffering=0))
            endpoint.close()
            endpoint = replacement
        ends.append(endpoint)
    os.set_blocking(ends[1].fileno(), False)
    return ends[0], ends[1]


def listening():
    try:
        with socket.create_connection((RTSP_HOST, RTSP_PORT), timeout=0.3):
            return True
    except OSError:
        return False


def wait_for_rtsp(server):
    deadline = time.monotonic() + 10
    while not STOP.is_set() and time.monotonic() < deadline:
        if server.poll() is not None:
            break
        if listening():
            return
        STOP.wait(0.25)
    if not STOP.is_set():
        raise RelayError("local RTSP listener did not start")


def watch_video(server, grant, media, ffmpeg, with_audio):
    os.set_blocking(ffmpeg.stdout.fileno(), False)
    pending = b""
    last_frame = 0
    deadline = time.monotonic() + FIRST_FRAME_TIMEOUT
    audio_deadline_set = False
    retry_delay = 5

    while not STOP.is_set():
        if server.poll() is not None:
            return retry_delay, False
        grant_status = grant.poll()
        if grant_status not in (None, 0):
            log(f"session grant process exited with status {grant.returncode}")
            return retry_delay, False
        can_retry_without_audio = with_audio and grant_status == 0
        if can_retry_without_audio and not last_frame and not audio_deadline_set:
            deadline = min(deadline, time.monotonic() + AUDIO_STARTUP_TIMEOUT)
            audio_deadline_set = True
        for name, process in (("media reader", media), ("RTSP publisher", ffmpeg)):
            if process.poll() is not None:
                log(f"{name} exited with status {process.returncode}")
                return retry_delay, can_retry_without_audio

        output = ffmpeg.stdout.read(4096)
        if output:
            *lines, pending = (pending + output).split(b"\n")
            for line in lines:
                key, _, value = line.partition(b"=")
                value = value.strip()
                if key != b"frame" or not value.isdigit():
                    continue
                frame = int(value)
                if frame > last_frame:
                    if last_frame == 0:
                        log("publishing live video and audio" if with_audio else "publishing live video")
                    last_frame = frame
                    deadline = time.monotonic() + VIDEO_IDLE_TIMEOUT
                    retry_delay = 2

        if time.monotonic() >= deadline:
            log("no recent video frames; refreshing the session")
            return retry_delay, can_retry_without_audio
        STOP.wait(0.25)

    return 0, False


def publish_attempt(server, publish_env, scratch, with_audio):
    python = X86_ROOT / "usr/local/bin/python3"
    libraries = f"{X86_ROOT}/usr/lib/x86_64-linux-gnu:{X86_ROOT}/usr/local/lib"
    media_env = {**publish_env, "HOME": "/nonexistent"}
    architecture = platform.machine()
    if architecture in ("aarch64", "arm64"):
        interpreter = (APP / "qemu-x86_64", "-L", X86_ROOT,
                       "-E", f"PYTHONHOME={X86_ROOT}/usr/local",
                       "-E", f"LD_LIBRARY_PATH={libraries}", python)
    elif architecture in ("x86_64", "amd64"):
        loader = X86_ROOT / "usr/lib/x86_64-linux-gnu/ld-linux-x86-64.so.2"
        interpreter = (loader, "--library-path", libraries, python)
        media_env["PYTHONHOME"] = str(X86_ROOT / "usr/local")
    else:
        raise RelayError("G1 relay supports Linux amd64 and aarch64")

    with contextlib.ExitStack() as stack:
        with private_session() as session:
            grant = start_process(
                stack,
                APP / "grant",
                "issue",
                stdin=session,
                stdout=subprocess.PIPE,
                cwd=scratch,
                env=publish_env,
            )

        audio_reader = audio_writer = None
        audio_input = ()
        audio_output = ("-an",)
        audio_runner = ()
        if with_audio:
            audio_reader, audio_writer = audio_pipe(stack)
            read_fd, write_fd = audio_reader.fileno(), audio_writer.fileno()
            audio_runner = ("--audio-fd", str(write_fd))
            audio_input = (
                "-thread_queue_size", "64", "-use_wallclock_as_timestamps", "1",
                "-probesize", "8192", "-analyzeduration", "500000",
                "-f", "aac", "-i", f"pipe:{read_fd}",
            )
            audio_output = (
                "-map", "1:a:0", "-c:a", "aac", "-profile:a", "aac_low",
                "-ar", "16000", "-ac", "1", "-b:a", "32k",
                "-max_interleave_delta", "250000",
            )

        media = start_process(
            stack,
            *interpreter,
            "-B",
            APP / "check_transport.py",
            "--sdk-dir",
            SDK_DIR,
            "--video",
            "--continuous",
            *audio_runner,
            stdin=grant.stdout,
            stdout=subprocess.PIPE,
            pass_fds=(audio_writer.fileno(),) if audio_writer is not None else (),
            cwd=APP,
            env=media_env,
            user=MEDIA_UID,
            group=MEDIA_GID,
            extra_groups=(),
        )
        grant.stdout.close()
        if audio_writer is not None:
            audio_writer.close()

        ffmpeg = start_process(
            stack,
            "ffmpeg",
            "-nostdin",
            "-hide_banner",
            "-loglevel",
            "error",
            "-nostats",
            "-progress",
            "pipe:1",
            "-thread_queue_size",
            "64",
            "-use_wallclock_as_timestamps",
            "1",
            "-fflags",
            "+genpts+discardcorrupt",
            "-probesize",
            "250000",
            "-analyzeduration",
            "1200000",
            "-f",
            "h264",
            "-i",
            "pipe:0",
            *audio_input,
            "-map",
            "0:v:0",
            "-c:v",
            "copy",
            *audio_output,
            "-f",
            "rtsp",
            "-rtsp_transport",
            "tcp",
            RTSP_SOURCE,
            stdin=media.stdout,
            stdout=subprocess.PIPE,
            pass_fds=(audio_reader.fileno(),) if audio_reader is not None else (),
            cwd=scratch,
            env=publish_env,
        )
        media.stdout.close()
        if audio_reader is not None:
            audio_reader.close()
        return watch_video(server, grant, media, ffmpeg, with_audio)


def main():
    for sig in (signal.SIGTERM, signal.SIGINT):
        signal.signal(sig, request_stop)
    resource.setrlimit(resource.RLIMIT_CORE, (0, 0))
    if listening():
        raise RelayError("loopback RTSP port is already in use")

    with tempfile.TemporaryDirectory(prefix="g1-relay-", dir="/tmp") as scratch:
        env = {
            "PATH": os.environ.get("PATH", os.defpath),
            "HOME": scratch,
            "TMPDIR": scratch,
            "LANG": "C.UTF-8",
        }
        with contextlib.ExitStack() as stack:
            server = start_process(
                stack, "go2rtc", "-config", APP / "rtsp.yaml",
                stdin=subprocess.DEVNULL, stdout=subprocess.DEVNULL,
                cwd=scratch, env=env,
            )
            wait_for_rtsp(server)
            if not STOP.is_set():
                log("local RTSP listener started")

            with_audio = True
            waiting_for_sdk = False
            while not STOP.is_set() and server.poll() is None:
                if not sdk_ready():
                    if not waiting_for_sdk:
                        log("waiting for the private SDK in /data/sdk (see installation instructions)")
                    waiting_for_sdk = True
                    STOP.wait(5)
                    continue
                waiting_for_sdk = False
                retry_without_audio = False
                try:
                    delay, retry_without_audio = publish_attempt(server, env, scratch, with_audio)
                except RelayError as error:
                    log(str(error))
                    delay = 15
                except OSError as error:
                    log(f"could not start source pipeline (errno {error.errno})")
                    delay = 10
                if retry_without_audio and not STOP.is_set():
                    log("retrying with video only")
                with_audio = not retry_without_audio
                STOP.wait(delay)

            if not STOP.is_set():
                raise RelayError("local RTSP server stopped")


if __name__ == "__main__":
    try:
        main()
    except RelayError as error:
        log(str(error))
        raise SystemExit(1) from None
    except OSError as error:
        log(f"local relay startup failed (errno {error.errno})")
        raise SystemExit(1) from None

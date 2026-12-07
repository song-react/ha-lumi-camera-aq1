"""Exercise the documented classic IOTC handshake without an AV login."""

import argparse
import ctypes
import json
from pathlib import Path
import re
import sys
from native_media import run_video_test


class SessionInfo(ctypes.Structure):
    _fields_ = [
        ("mode", ctypes.c_ubyte),
        ("side", ctypes.c_char),
        ("uid", ctypes.c_char * 21),
        ("remote_ip", ctypes.c_char * 17),
        ("remote_port", ctypes.c_ushort),
        ("tx_packets", ctypes.c_uint),
        ("rx_packets", ctypes.c_uint),
        ("version", ctypes.c_uint),
        ("vendor", ctypes.c_ushort),
        ("product", ctypes.c_ushort),
        ("group", ctypes.c_ushort),
        ("remote_nat", ctypes.c_ubyte),
        ("secure", ctypes.c_ubyte),
    ]


def method(sdk, name, params, result=ctypes.c_int):
    function = getattr(sdk, name)
    function.argtypes = params
    function.restype = result
    return function


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--sdk-dir", type=Path, required=True)
    parser.add_argument("--offline", action="store_true")
    parser.add_argument("--tcp-relay-only", action="store_true")
    parser.add_argument("--video", action="store_true")
    parser.add_argument("--continuous", action="store_true")
    parser.add_argument("--audio-fd", type=int)
    args = parser.parse_args()
    sdk = ctypes.CDLL(args.sdk_dir / "libIOTCAPIs.so", mode=ctypes.RTLD_GLOBAL)
    version = ctypes.c_uint()
    method(sdk, "IOTC_Get_Version", [ctypes.POINTER(ctypes.c_uint)], None)(ctypes.byref(version))
    dotted_version = ".".join(str(version.value >> shift & 255) for shift in (24, 16, 8, 0))
    status_output = sys.stderr if args.video else sys.stdout
    def report(*message):
        print(*message, file=status_output, flush=True)

    report(f"Native IOTC SDK version: {dotted_version}")

    initialize = method(sdk, "IOTC_Initialize2", [ctypes.c_ushort])
    allocate_session = method(sdk, "IOTC_Get_SessionID", [])
    connect = method(sdk, "IOTC_Connect_ByUID_Parallel", [ctypes.c_char_p, ctypes.c_int])
    session_status = method(sdk, "IOTC_Session_Check", [ctypes.c_int, ctypes.POINTER(SessionInfo)])
    close_session = method(sdk, "IOTC_Session_Close", [ctypes.c_int], None)
    deinitialize = method(sdk, "IOTC_DeInitialize", [])
    if args.offline:
        report("Native IOTC entry points loaded")
        return 0

    try:
        grant = json.loads(sys.stdin.buffer.read(2048))
        uid = grant["uid"]
        if not isinstance(uid, str) or re.fullmatch(r"[A-Za-z0-9-]{12,32}", uid) is None:
            raise ValueError
    except (ValueError, KeyError, TypeError):
        report("Native IOTC did not receive a valid G1 UID")
        return 2

    status = initialize(0)
    report(f"Native IOTC initialization: {status}")
    if status != 0:
        return 3
    try:
        if args.tcp_relay_only:
            method(sdk, "IOTC_TCPRelayOnly_TurnOn", [], None)()
            method(sdk, "IOTC_Setup_LANConnection_Timeout", [ctypes.c_uint], None)(0)
            report("Native IOTC using the SDK TCP relay option")

        session = allocate_session()
        if session < 0:
            report(f"Native IOTC session allocation: {session}")
            return 4

        status = connect(uid.encode("ascii"), session)
        report(f"Native IOTC connection result: {status}")
        if status < 0:
            return 5

        try:
            info = SessionInfo()
            result = session_status(status, ctypes.byref(info))
            if result != 0:
                report(f"Native IOTC session status: {result}")
                return 6
            mode = {0: "P2P", 1: "relay", 2: "LAN"}.get(info.mode, "unknown")
            report(f"Native IOTC mode: {mode}, secure transport: {bool(info.secure)}")
            if args.video:
                if mode != "relay":
                    return 7
                return run_video_test(status, grant, method, report, args.continuous, args.sdk_dir, args.audio_fd)
            return 0
        finally:
            close_session(status)
    finally:
        deinitialize()


if __name__ == "__main__":
    raise SystemExit(main())

"""Read live G1 video over an established IOTC relay session."""

import ctypes as c
import json
import os
import struct
import sys
import threading
import time


class FrameCipher:
    def __init__(self, bind, key):
        ssl = c.CDLL("libcrypto.so.3")
        self.new = bind(ssl, "EVP_CIPHER_CTX_new", [], c.c_void_p)
        self.free = bind(ssl, "EVP_CIPHER_CTX_free", [c.c_void_p], None)
        self.init = bind(ssl, "EVP_EncryptInit_ex", [c.c_void_p] * 5)
        self.update = bind(ssl, "EVP_EncryptUpdate", [c.c_void_p, c.c_void_p, c.POINTER(c.c_int), c.c_void_p, c.c_int])
        self.cipher = bind(ssl, "EVP_chacha20", [], c.c_void_p)()
        self.key = c.create_string_buffer(key)

    def decode(self, frame):
        if len(frame) < 9:
            return None
        count = frame[8]
        if count == 0 or len(frame) <= 57:
            return frame[9:]
        table_end = 9 + 8 * count
        if table_end > len(frame):
            return None

        payload = bytearray(frame[table_end:])
        context = self.new()
        if not context:
            raise RuntimeError("could not allocate ChaCha20 context")
        try:
            iv = c.create_string_buffer(bytes(8) + frame[:8])
            length = c.c_int()
            view = (c.c_char * len(payload)).from_buffer(payload)
            for offset, size in struct.iter_unpack("<II", frame[9:table_end]):
                if offset == 0 or offset + size > len(payload):
                    return None
                for start in range(offset + 32, offset + size - 16, 160):
                    block = c.byref(view, start)
                    if self.init(context, self.cipher, None, self.key, iv) != 1:
                        raise RuntimeError("ChaCha20 initialization failed")
                    if self.update(context, block, c.byref(length), block, 16) != 1 or length.value != 16:
                        raise RuntimeError("could not decrypt the video block")
            return payload
        finally:
            self.free(context)


def receive_video(channel, av, bind, report, decrypt, continuous, start_audio=None):
    integer = c.POINTER(c.c_int)
    read_frame = bind(av, "avRecvFrameData2", [
        c.c_int, c.c_void_p, c.c_int, integer, integer, c.c_void_p, c.c_int, integer, c.POINTER(c.c_uint),
    ])
    frame = c.create_string_buffer(4 * 1024 * 1024)
    metadata = c.create_string_buffer(256)
    actual = c.c_int()
    expected = c.c_int()
    info_size = c.c_int()
    index = c.c_uint()
    received = written = 0
    codec = None
    out = sys.stdout.buffer
    until = time.monotonic() + 15
    while time.monotonic() < until and (continuous or written < 75):
        result = read_frame(channel, frame, len(frame), c.byref(actual), c.byref(expected),
                            metadata, len(metadata), c.byref(info_size), c.byref(index))
        if result in (-20012, -20013, -20014):
            time.sleep(0.025)
            continue
        if result < 0:
            report(f"Native AV frame receive: {result}")
            break
        if result < 9 or result > len(frame) or info_size.value < 2:
            continue
        frame_codec = struct.unpack_from("<H", metadata)[0]
        if frame_codec not in (0x4E, 0x50):
            continue
        received += 1
        video = decrypt(frame[:result])
        if not video or not video.startswith((b"\x00\x00\x01", b"\x00\x00\x00\x01")):
            continue
        if codec is None:
            codec = frame_codec
            report(f"Native AV codec: {'H.264' if codec == 0x4E else 'HEVC'}")
            if start_audio is not None:
                start_audio()
        if codec != frame_codec:
            continue
        out.write(video)
        if continuous:
            out.flush()
            until = time.monotonic() + 15
        written += 1
    out.flush()
    report(f"Native AV video packets: {received} received, {written} emitted")
    return 0 if written >= 30 else 10


def run_video_test(session, grant, bind, report, continuous, sdk_dir, audio_fd=None):
    key = bytes.fromhex(grant["media_key"])
    public = bytes.fromhex(grant["public_key"])
    if len(key) != 32 or len(public) != 32 or not grant["sign"]:
        report("Native AV did not receive a signed video grant")
        return 8
    cipher = FrameCipher(bind, key)
    account = json.dumps({"public_key": public.hex(), "sign": grant["sign"], "account": "admin"},
                         separators=(",", ":")).encode()
    av = c.CDLL(sdk_dir / "libAVAPIs.so")
    initialize = bind(av, "avInitialize", [c.c_int])
    deinitialize = bind(av, "avDeInitialize", [])
    start = bind(av, "avClientStart2", [c.c_int, c.c_char_p, c.c_char_p, c.c_uint,
                 c.POINTER(c.c_uint), c.c_ubyte, c.POINTER(c.c_int)])
    stop = bind(av, "avClientStop", [c.c_int], None)
    control = bind(av, "avSendIOCtrl", [c.c_int, c.c_uint, c.c_void_p, c.c_int])
    result = initialize(4)
    report(f"Native AV initialization: {result}")
    if result < 0:
        return 8
    try:
        service = c.c_uint()
        resend = c.c_int()
        channel = start(session, account, b"", 10, c.byref(service), 0, c.byref(resend))
        report(f"Native AV signed login: {channel}")
        if channel < 0:
            return 9
        payload = c.create_string_buffer(8)
        audio_stop = threading.Event()
        audio_thread = None

        def start_audio():
            nonlocal audio_thread
            from audio_frames import receive_audio

            status = control(channel, 0x0300, payload, len(payload))
            report(f"Native AV audio start command: {status}")
            if status < 0:
                raise RuntimeError("camera did not start its audio channel")
            audio_thread = threading.Thread(
                target=receive_audio,
                args=(channel, av, bind, report, cipher, audio_fd, audio_stop), daemon=True,
            )
            audio_thread.start()

        try:
            result = control(channel, 0x01FF, payload, len(payload))
            report(f"Native AV start command: {result}")
            if result < 0:
                return 10
            try:
                return receive_video(channel, av, bind, report, cipher.decode, continuous,
                                     start_audio if audio_fd is not None else None)
            finally:
                audio_stop.set()
                if audio_thread is not None:
                    audio_thread.join(timeout=2)
                elif audio_fd is not None:
                    os.close(audio_fd)
                control(channel, 0x02FF, payload, len(payload))
        finally:
            stop(channel)
    finally:
        deinitialize()

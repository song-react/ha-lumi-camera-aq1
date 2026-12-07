"""Read authenticated G1 camera audio as an FFmpeg ADTS stream."""

import ctypes as c
import os
import struct


AAC_LATM = 0x88
ADTS_RATES = (96000, 88200, 64000, 48000, 44100, 32000, 24000, 22050, 16000, 12000, 11025, 8000, 7350)
ADTS_CHANNELS = (0, 1, 2, 3, 4, 5, 6, 8)


def decrypt_audio(cipher, packet):
    """Use a signed AV session's existing FrameCipher bindings on one audio packet."""
    if len(packet) < 24:
        return packet
    context = cipher.new()
    if not context:
        raise RuntimeError("could not allocate G1 audio ChaCha20 context")
    try:
        iv = c.create_string_buffer(bytes(8) + packet[:8])
        payload = bytearray(packet[8:])
        view = (c.c_char * len(payload)).from_buffer(payload)
        length = c.c_int()
        if cipher.init(context, cipher.cipher, None, cipher.key, iv) != 1:
            raise RuntimeError("could not initialize G1 audio ChaCha20")
        if cipher.update(context, view, c.byref(length), view, len(payload)) != 1:
            raise RuntimeError("could not decrypt G1 audio")
        if length.value != len(payload):
            raise RuntimeError("invalid G1 audio decryption length")
        return bytes(payload)
    finally:
        cipher.free(context)


def adts_info(packet):
    """Validate one complete ADTS frame and return its sample rate and channels."""
    if len(packet) < 7 or packet[0] != 0xFF or packet[1] & 0xF6 != 0xF0:
        raise ValueError("missing G1 audio ADTS sync")
    frame_size = ((packet[3] & 3) << 11) | (packet[4] << 3) | (packet[5] >> 5)
    header_size = 7 if packet[1] & 1 else 9
    if frame_size != len(packet) or frame_size <= header_size:
        raise ValueError("invalid G1 audio ADTS frame length")
    rate_index = (packet[2] >> 2) & 0x0F
    channel_index = ((packet[2] & 1) << 2) | (packet[3] >> 6)
    if rate_index >= len(ADTS_RATES) or channel_index == 0:
        raise ValueError("unsupported G1 audio ADTS format")
    return ADTS_RATES[rate_index], ADTS_CHANNELS[channel_index]


def receive_audio(channel, av, bind, report, cipher, fd, stop):
    receive = bind(av, "avRecvAudioData", [
        c.c_int, c.c_void_p, c.c_int, c.c_void_p, c.c_int, c.POINTER(c.c_uint),
    ])
    payload = c.create_string_buffer(32768)
    metadata = c.create_string_buffer(256)
    index = c.c_uint()
    announced = False

    with os.fdopen(fd, "wb", buffering=0) as output:
        capacity = os.fpathconf(fd, "PC_PIPE_BUF")
        while not stop.is_set():
            c.memset(metadata, 0, len(metadata))
            size = receive(channel, payload, len(payload), metadata, len(metadata), c.byref(index))
            if size in (0, -20012, -20013, -20014):
                stop.wait(0.02)
                continue
            if size < 0 or size > len(payload):
                report(f"Native AV audio receive ended: {size}")
                return
            if struct.unpack_from("<H", metadata)[0] != AAC_LATM:
                continue

            try:
                packet = decrypt_audio(cipher, payload[:size])
                rate, channels = adts_info(packet)
            except ValueError:
                continue
            if len(packet) > capacity:
                continue
            try:
                output.write(packet)
            except BlockingIOError:
                continue
            except BrokenPipeError:
                return
            if not announced:
                report(f"Native AV audio: AAC ADTS, {rate} Hz, {channels} channels")
                announced = True

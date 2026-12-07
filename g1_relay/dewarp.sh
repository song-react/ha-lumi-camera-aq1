#!/bin/sh
set -eu
set -o pipefail

if [ "$#" -ne 1 ]; then
    echo "G1 dewarp needs a local go2rtc output address" >&2
    exit 2
fi
case "$1" in
    rtsp://127.0.0.1:28556/*) ;;
    *)
        echo "G1 dewarp output must use the local RTSP listener" >&2
        exit 2
        ;;
esac

ffmpeg -nostdin -hide_banner -loglevel error \
    -rtsp_transport tcp -timeout 10000000 -i rtsp://127.0.0.1:28556/g1 \
    -map 0:v:0 -an \
    -vf 'fps=15,scale=out_range=tv:out_chroma_loc=left,format=yuv420p' \
    -color_range tv -chroma_sample_location left -f yuv4mpegpipe pipe:1 \
| GOMAXPROCS=2 /opt/g1/g1-dewarp -calibration /opt/g1/cylindrical.json \
| ffmpeg -nostdin -hide_banner -loglevel error \
    -f yuv4mpegpipe -i pipe:0 \
    -rtsp_transport tcp -timeout 10000000 -i rtsp://127.0.0.1:28556/g1 \
    -map 0:v:0 -map '1:a:0?' -c:a copy -max_interleave_delta 250000 \
    -c:v libx264 -preset ultrafast -tune zerolatency -threads 2 \
    -g 30 -x264-params repeat-headers=1 \
    -pix_fmt yuv420p -color_range tv -chroma_sample_location left \
    -f rtsp -rtsp_transport tcp "$1"

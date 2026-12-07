# Aqara G1 live relay

This Home Assistant OS app supports the Aqara G1 model `lumi.camera.aq1`.

After starting the app, provide your licensed vendor SDK and your own Xiaomi Home session in the app's private `/data` directory. See the [installation instructions](https://github.com/song-react/ha-lumi-camera-aq1#本地构建与授权).

Use `rtsp://127.0.0.1:28556/g1-wide` in Generic Camera for corrected video and camera audio. Use `rtsp://127.0.0.1:28556/g1` for the original view. These addresses are reachable by Home Assistant Core on the same HAOS host.

For Apple Home live audio, enable audio on the HomeKit Bridge camera. Event recording in Apple Home requires a linked motion sensor, an Apple home hub, and iCloud+.

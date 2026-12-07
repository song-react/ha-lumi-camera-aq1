# lumi.camera.aq1 Relay for Home Assistant

在 Home Assistant OS 上为 `lumi.camera.aq1` 提供原画、校正画面和直播声音。应用使用设备所有者的米家授权，无需在宿主机运行米家客户端。

可以和 Xiaomi Home 集成同时使用。HA 的 Generic Camera 和 HomeKit Bridge 可以读取本应用的音视频流。

## 验证范围

- 已在 ARM64 HAOS 上实测直播和声音。源码包含 ARM64 和 Intel `amd64` 两种构建定义，Intel 真机直播仍待验证。设备固件和区服可能影响兼容性。
- HA Core 可读取 `rtsp://127.0.0.1:28556/g1` 原画和 `rtsp://127.0.0.1:28556/g1-wide` 宽视角校正流。两路均带摄像头原声，地址只监听 HAOS 本机。

## 本地构建与授权

在 Home Assistant OS 中打开「设置 → 应用 → 安装应用」，从右上角「仓库」添加 `https://github.com/song-react/ha-lumi-camera-aq1`，再安装并启动应用。容器镜像可从干净的源码构建。首次启动后，请按 [SDK 安装说明](g1_relay/sdk/README.md) 从 HAOS 主机终端导入自己获准使用的 SDK。

把 `g1_relay` 文件夹复制到 HAOS 的[本地应用目录](https://contributors.home-assistant.io/apps/first-app/) 后，也可以用 CLI 安装。

```sh
ha store reload
ha apps install local_g1_relay
ha apps start local_g1_relay
```

已有同名应用时，先保存当前可用部署与私密备份，再迁移。

应用从自己的 `/data/relay.json` 读取米家授权，格式见 `relay.example.json`。可导入本人已有的兼容会话，或按 `login.example.json` 准备本机授权输入。请使用设备所在的米家区服。以下命令用本地安装的容器名举例。从应用商店安装时，先用 `docker ps --format '{{.Names}}'` 找到以 `_g1_relay` 结尾的对应容器名。

```sh
umask 077
docker exec -i app_local_g1_relay /opt/g1/grant init < login.json > relay.json
docker cp relay.json app_local_g1_relay:/data/relay.json
docker exec app_local_g1_relay chmod 600 /data/relay.json
```

已有兼容的会话时，从复制文件开始。请使用米家设备列表里的 G1 DID 与正确区服。应用会在取流前核对设备归属和型号。日志显示 `publishing live video` 后，通过 Generic Camera 预览 RTSP。已有 Apple Home 配对时，可在原摄像头实体上更新流源，沿用原 HomeKit Bridge 条目。

通过 Apple Home 听声音时，在 [HomeKit Bridge](https://www.home-assistant.io/integrations/homekit/) 摄像头选项中启用音频。设置 HomeKit 安防视频需为现有配件关联可用的移动事件或传感器，并在 Apple 家庭中使用可用中枢及 iCloud+。

## 私用迁移

1. 从旧 HAOS 下载私密 HA 备份，并单独保存本地应用源码、获准使用的 SDK 和许可。HA 备份可能含授权、配对、SDK 或本地构建镜像，请仅作私用。
2. 在目标设备安装 HAOS 并恢复备份。更换 CPU 架构时，在目标机重新构建应用。验证 HomeKit 时先停止旧实例，避免同一个已配对的配件在两台机器上同时广播。
3. 核对应用 `/data/relay.json` 是否已经恢复且权限为 `0600`。待应用出流后，用 HA 和 Apple Home 分别验证。会话失效时，更新自己的授权文件。
4. 原先已接入 G1 移动事件时，一并恢复传感器配置，并检查 HomeKit 配件仍关联该传感器。Apple 家庭的录像由家居中枢处理。

参考 [HA 官方备份与恢复](https://www.home-assistant.io/common-tasks/general/backups/) 和 [Supervisor 的应用备份范围](https://contributors.home-assistant.io/apps/how-apps-work/)。

## 隐私与许可

直播依赖米家授权和厂商的中继服务。应用不含遥测。HAOS 本机进程可以读取 RTSP 流。请仅在自己的 HAOS 上保存账号授权文件，其权限限定为 `0600`。

本项目提供 [MIT 许可](LICENSE)。复用的 go2rtc 代码保留原 [MIT 版权与许可声明](g1_relay/src/grant/LICENSE.go2rtc)。厂商 SDK 适用其自身许可，由使用者在自己的 HAOS 私下提供。

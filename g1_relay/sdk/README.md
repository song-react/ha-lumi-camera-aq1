# 本地 SDK

应用需要兼容的 Linux x86-64（glibc）厂商 SDK。请向厂商获取并遵守相应的许可，安装前核对该版本的兼容性和安全更新。

应用启动后，在 HAOS 主机终端将两个库及其许可放入应用私有的 `/data/sdk`。用 `docker ps --format '{{.Names}}'` 查看容器名。以下用本地安装的应用举例。

```sh
app_container=app_local_g1_relay
docker exec "$app_container" mkdir -m 755 -p /data/sdk
docker cp -L libIOTCAPIs.so "$app_container:/data/sdk/libIOTCAPIs.so"
docker cp -L libAVAPIs.so "$app_container:/data/sdk/libAVAPIs.so"
docker cp LICENSE "$app_container:/data/sdk/LICENSE"
docker exec "$app_container" chmod 644 /data/sdk/libIOTCAPIs.so /data/sdk/libAVAPIs.so /data/sdk/LICENSE
```

三个文件应归 root 所有。服务会自动检测这些文件。请勿把 SDK 复制到仓库或镜像构建目录。

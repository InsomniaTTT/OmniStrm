# OmniStrm.Webhook (Emby 4.8 / 4.9 开源插件)

基于 Emby 官方公开的 .NET 8 插件 SDK（`ILibraryManager.ItemRemoved`）实现的极简开源 Webhook 插件，用于在 Emby 中删除媒体时实时发送标准 `library.deleted` JSON 回调给 **OmniStrm**（无需 Emby Premiere，不修改 Emby 本体）。

> 如果你使用的是 **Emby Premiere** 或 **Jellyfin**，无需安装本插件，直接在内置 Webhook 中填入 OmniStrm 提供的回调地址即可。

## 编译

```bash
# 方式 1：使用 Emby 容器内 /system 目录的 SDK DLL 直接编译（推荐，无需外网还原）
dotnet build -c Release -p:EmbySystemDir=/path/to/emby-system

# 方式 2：使用 NuGet 官方 MediaBrowser.Server.Core 编译
dotnet build -c Release
```

## 安装与配置

1. 将编译生成的 `OmniStrm.Webhook.dll` 放入 Emby 的插件目录（如 `/config/plugins/OmniStrm.Webhook.dll`）。
2. 在 `/config/plugins/configurations/OmniStrm.Webhook.xml` 中写入你的 OmniStrm 地址与在 OmniStrm WebUI 生成的 Webhook 密钥：

```xml
<?xml version="1.0" encoding="utf-8"?>
<PluginConfiguration>
  <Enabled>true</Enabled>
  <WebhookUrl>http://192.168.1.10:15000/api/emby/webhook</WebhookUrl>
  <WebhookToken>你的32位Webhook密钥</WebhookToken>
</PluginConfiguration>
```

3. 重启 Emby 容器即可生效。默认建议在 OmniStrm 中保持「先入待删列表，人工确认后再删 115」模式。

# 同频 LAN Windows x64 打包

## Go 桌面版、服务端与离线管理工具

在 Windows 使用 PowerShell 7。按[开发与测试](../docs/开发与测试.md)生成网页资源及三个生产程序，放在同一目录。保留构建时的 Go SDK、模块缓存及 npm 依赖。使用 Node.js 24、NSIS 3 和 7-Zip。新目录用于出包，已有目录只能复核。

桌面安装版及免安装版均内置 codex-acp 和专用 Node.js，自动识别并复用用户已安装的 Codex。无需单独安装适配器、Node.js 或 npm。服务端与管理包不包含该运行目录。只在打包机执行以下依赖准备命令。请使用带原版 LICENSE 的 Windows x64 Node.js 24，复核时沿用同一构建输入。

```powershell
npm ci --prefix tools/pack/acp --omit=optional --ignore-scripts
```

打包只复制 Node.js 程序和锁定的适配器入口，合并相关许可，发布清单记录两者的版本及文件摘要。升级适配器时需同步更新打包依赖锁、入口摘要和协议回归测试。

```powershell
node tools/pack/windows.mjs --bin out/tp-go --out out/windows-x64
node tools/pack/windows.mjs --bin out/tp-go --out out/windows-x64 --check --exercise
node --test test/go-pack.test.mjs
node test/go-installer.mjs --bin out/tp-go
```

仅发布客户端时，输入目录只需提供生产构建的 `tongpin-desktop.exe`。打包和复核都加 `--desktop-only`。此模式生成安装包、免安装包、摘要和发布清单，演练只启动隔离的免安装客户端。

```powershell
node tools/pack/windows.mjs --desktop-only --bin out/tp-go --out out/windows-desktop-x64
node tools/pack/windows.mjs --desktop-only --bin out/tp-go --out out/windows-desktop-x64 --check --exercise
```

三个 Windows 程序的分发目录和安装后的程序目录均包含项目 [MIT 许可](../LICENSE) 的副本 `LICENSE.txt` 和依赖声明 `THIRD-PARTY.txt`。

输出包括安装包、桌面免安装 ZIP、独立服务端 ZIP、`Tongpin-Admin-<版本>-x64.zip`、`SHA256SUMS.txt` 和 `release.json`。安装版使用当前用户的 `Programs\Tongpin-Go`。服务端单独部署，离线管理包包含 Go 管理程序和[操作说明](../docs/Windows%20离线管理与恢复.md)。

打包时只在未签名程序的暂存副本中写入 Windows 文件版本、产品版本和桌面图标。已有签名或证书表的程序按原字节打包，请在签名前准备好版本和图标。使用 `-trimpath` 构建三个程序，建议保留发行参数 `-ldflags '-s -w'`。桌面程序需 `-tags production -ldflags '-s -w -H windowsgui'`。

构建会逐项对比解包文件与暂存副本，核验 Go 依赖、版本、许可、签名状态，确认管理包无需 Node 运行时。复核需要同一组构建输入。打包和复核均不运行安装器。未签名产物的摘要仅用于文件一致性检查。

可选的 `--exercise` 会启动解包后的免安装版，用独立资料目录检查桌面启动、命令查询和正常退出，再用包内服务端和管理工具运行 V2 备份、恢复与回退演练。需要本机 WebView2，全程使用合成数据。

最后一条命令单独演练静默安装、占用超时、释放后覆盖升级及卸载保留用户资料。它从 out 内的生产构建生成两份临时 NSIS 安装器，编译时固定独立目录、快捷方式和 INI 卸载记录，隔离桌面数据目录。两次使用同一桌面程序。升级用只读共享句柄阻止覆盖，卸载用允许写入、禁止删除的句柄单独验证。退出请求只发送一次，卸载在原有的 100 次等待内同时检查写入和实际删除结果，每次等待 100 毫秒。持续占用时保留程序和登记，释放后才清理程序和快捷方式。真实托盘退出、HKCU 登记及标准账户操作仍需在隔离 Windows 账户验收。

| 构建输入 | 默认位置 | 可覆盖的环境变量 |
| --- | --- | --- |
| Go 与模块缓存 | `build-tools/proactive-check/go/bin/go.exe`、`build-tools/go-work/pkg/mod`，不存在时使用系统 Go | `GOEXE`、`GOMODCACHE` |
| NSIS 编译器、许可 | `build-tools/nsis/compiler/Bin/makensis.exe`、`build-tools/nsis/compiler/COPYING` | `MAKENSIS`、`NSIS_COPYING` |
| 7-Zip | `build-tools/nsis/seven/7z.exe` | `SEVENZIP` |
### 自测内置适配器

将免安装包完整解压到独立测试目录，在仓库根目录执行。示例将测试程序编译到解包副本，正式发布目录保持不变。将 `TP_TEST_CODEX_BIN` 指向可信的本机 Codex CLI 测试程序，使用与本版本验证过的 0.180.0。测试会隔离用户配置并使用本机模拟模型。测试时不需要全局 Node.js、npm 或 codex-acp。

```powershell
$copy = (Resolve-Path .\out\acp-check\Tongpin).Path
$env:TP_TEST_CODEX_BIN = (Get-Command codex.exe).Source
$env:TP_TEST_BUNDLED_ACP = '1'
try {
    go test -mod=readonly -c -o "$copy\settings.test.exe" ./internal/desktop/assistant
    if ($LASTEXITCODE) { throw '助手检测测试构建失败' }
    & "$copy\settings.test.exe" '-test.run=^TestBundledDiscovery

安装器使用 `pack/go-installer.nsi`。桌面端和服务端使用各自的嵌入资源。升级前保留上一版本的程序和数据备份。管理工具只处理 V2 库。
 '-test.v'
    if ($LASTEXITCODE) { throw '本机 Codex 检测失败' }
    go test -mod=readonly -c -o "$copy\verify.test.exe" ./internal/desktop/codex
    if ($LASTEXITCODE) { throw 'ACP 测试构建失败' }
    & "$copy\verify.test.exe" '-test.run=^TestInstalledACP

安装器使用 `pack/go-installer.nsi`。桌面端和服务端使用各自的嵌入资源。升级前保留上一版本的程序和数据备份。管理工具只处理 V2 库。
 '-test.v' '-test.timeout=4m'
    if ($LASTEXITCODE) { throw '内置 ACP 联调失败' }
} finally {
    Remove-Item Env:TP_TEST_BUNDLED_ACP
    Remove-Item Env:TP_TEST_CODEX_BIN
}
```

## 升级边界

安装器使用 `pack/go-installer.nsi`。桌面端和服务端使用各自的嵌入资源。升级前保留上一版本的程序和数据备份。管理工具只处理 V2 库。

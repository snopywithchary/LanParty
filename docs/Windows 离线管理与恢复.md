# Windows 离线管理与恢复

本工具管理同频 V2 群服务，支持停服审计、备份、校验、恢复、群主核验及摘要管理。独立的 Go 程序可以直接运行。旧 Node 服务端数据转换已经结束，不能将原来的 JSON 和 history 目录直接交给 V2 服务。

## 操作前检查

停止服务，确认没有第二个写入者。使用保存密钥的同一台电脑、同一 Windows 账户，在完整解压的 Tongpin-Admin 目录打开 PowerShell 7。下面的示例使用独立备份和还原目录。目标目录必须尚未创建，父目录必须存在，目标不能位于源目录内。每步核对退出码和 `ok`，失败时先停止后续操作。

```powershell
$admin = (Resolve-Path .\tongpin-admin.exe).Path
$new = 'D:\Tongpin\server-data'
& $admin audit --source $new
```

核对服务端 ID、逐群指纹、消息首尾、回执、附件和知识记录。已导入群保留的来源映射和历史游标属于 V2 完整性校验的一部分。请勿编辑数据库或单独替换密钥。

## Go 服务端附件升级

升级前停服，用原版管理工具备份并校验，保留完整备份。新版服务端首次启动或新版管理工具首次写入旧库时，会将数据库从 v4 升到 v5。原版服务端和管理工具无法打开 v5 库，回退须使用升级前的备份。

升级会逐条核验历史附件，耗时取决于文件总量。发现缺失或损坏时会回滚。数据库提交后才清理重复副本，若清理中断，下次启动会继续。仅执行备份、校验或恢复会保留原有附件布局。旧备份可用新版工具恢复到新目录，再启动新版服务端完成升级。

## 备份与恢复

保持 Go 服务端停止，使用生成数据库时的 Windows 账户。备份中的 `server.key` 受当前账户 DPAPI 保护。按同机同账户方式恢复，换机前须另做密钥迁移验证。

```powershell
$snapshot = 'D:\Tongpin\server-data-snapshot'
$restored = 'D:\Tongpin\server-data-restored'
& $admin backup --source $new --target $snapshot
& $admin verify --source $snapshot
& $admin restore --source $snapshot --target $restored
& $admin audit --source $restored
```

`backup` 获取目录独占锁，在副本中恢复已提交的 WAL，并用 SQLite 备份接口生成快照。备份清单校验主库、受保护的密钥和已引用文件。保留整个备份目录。恢复前后比较两次 `audit` 报告的 `serverId` 和各群 `fingerprint`，两者都应相同。启动还原实例前先完成对比，后续入群和发帖会更新数据。

## 停写核验与摘要管理

管理命令在服务端停止后执行。`pause` 只暂停单群的摘要整理，成员仍然可以聊天。切换前需另行阻止新写入、等待在途请求完成并关闭旧实例。

```powershell
& $admin status --source $new
& $admin verify-owner --source $new --group $group --public-key $publicKey
& $admin diff --source $new --baseline $snapshot
```

`$group` 使用报告中的十位群号。`$publicKey` 使用群主在「群资料 → 设置 → 本机群身份公钥」中核对的公钥。核验不会转让群主身份。`status` 显示群状态和摘要积压。`diff` 对照同一服务端的已验证备份，成功执行后仍须检查 `changes.equal` 和逐群差异。

| 操作 | 附加参数 | 用途 |
| --- | --- | --- |
| `pause`、`resume` | `--source $new --group $group` | 暂停、恢复该群的摘要整理 |
| `retry` | `--source $new --group $group` | 解除累计失败阻塞，等待工作端重新领取 |
| `rebuild` | `--source $new --group $group --target $beforeRebuild` | 将当前库备份到全新目录并验证，再清空所选群的摘要进度。保留知识、消息和暂停状态 |

## 切换与回退

保留升级前程序及对应原库。首次启用前比对新库和经校验的切换点备份，同时核验群主公钥和关键历史。切换后若需要回退，先停止新服务并再次比对。若已经产生新写入，先备份并校验新增数据，保留差异清单，先处理差异再决定回退。禁止直接用旧库覆盖新数据。

## 失败处理

| 报告中的错误码 | 处理办法 |
| --- | --- |
| `owner_invalid`、`owner_mismatch` | 在群主电脑上核对该群的本机身份公钥 |
| `in_use`、`target_exists` | 先停止使用源目录的服务，或另选新目标 |
| `audit_failed`、`verify_failed`、`restore_failed` | 检查账户、目录权限、完整备份与校验清单。保持故障目录隔离，不覆盖现有数据 |
| `server_mismatch`、`source_changed` | 重新核对服务端身份、停写状态及所选备份 |

# 项目连续备份与只读恢复

项目管理员在 MeldLoop 的「成员与运行设置 → 项目备份」查看最近可恢复的数据时间、机外验证完成时间和覆盖范围。距离快照采集超过一小时，工作台显示超时。上传或恢复失败时，工作台继续显示上一份通过验证的快照。

运行备份的 Mac 需要已登录私人 OneDrive 的桌面客户端和可使用 Foundation、cryptography 的 Python 3.11 或更新版本。将 PM 服务配置的 `backup_status_directory` 与下述 `--status` 指向同一个本地目录。每个项目使用独立回执，服务只向具有该项目成员管理权限的人提供状态。

```sh
python3 scripts/lfp10_onedrive_backup.py "$project_id" \
  --cloud "$private_onedrive_folder" --keys "$private_key_folder" \
  --status "$receipt_folder" --capture "$capture_program" \
  --restore "$restore_program" --interval 1800
```

两个适配程序都使用绝对文件路径调用。

- 采集程序依次接收项目 UUID、新密文路径、新密钥路径。它负责取得同批次的一致数据、按所选范围打包，并生成 AES-256-GCM 密文（12 字节 nonce、密文、16 字节认证标签）。密钥文件保存 64 位十六进制字符，使用仅当前账户可读写的权限。密钥目录位于同步目录之外。
- 验证程序接收同一项目 UUID、从 OneDrive 重新下载的密文路径及密钥路径。它负责在隔离环境中解密、启动工作台，并读回该项目的预期数据。验证成功返回退出码 0，失败返回非零。
- 工作进程会在上传前核验密文认证标签和目标目录的共享状态。OneDrive 确认上传后，工作进程释放该文件的本地缓存，验证仅在线状态，重新下载，再核对摘要并调用验证程序。全部通过后才推进恢复点。
- 默认每 30 分钟尝试一次。`--count 1` 只运行一轮。长任务结束后至多补跑一个错过的时段。同一回执目录内的项目锁阻止同时采集。常驻运行需由部署方在活跃时段启动此命令。工作台会根据已保存的采集时间继续计算数据滞后。

## 采集运行中的任务

旧适配程序沿用默认范围 `settled_tasks`。为单项目实例部署在途恢复时，给同一条备份命令加上 `--scope live_read_only`，并配置实现以下约定的采集和恢复程序。

1. 采集端根据项目 UUID 选定本地目录和数据库。传入 `stage_live_snapshot(source, roots, destination, dump_command)`。`roots` 列出该项目的 Git 仓库（含 `.git` 与未提交文件）、执行记录、原线程、任务指令及预算账本。`destination` 使用源目录以外、仅当前账户可访问的新路径。`dump_command` 在专用项目库上执行 `mysqldump --single-transaction --skip-lock-tables` 并显式列出所需的 InnoDB 表。共享实例需先实现跨表一致的项目过滤。数据库导出期间保持表结构稳定。
2. 采集器支持具有一致 inode、纳秒修改与状态变更时间的本地文件系统，以及普通文件和目录。它在数据库事务的前后复核文件树，发现变化就丢弃暂存并重试。持续写入可能耗尽尝试次数，调度器会报告失败并保留上次已验证的点。每轮回执的采集时间按进入采集程序前的时刻保守计，用于估算数据年龄。
3. 恢复端读取环境变量 `MELDLOOP_BACKUP_SCOPE`，解密并导入空库，在独立目录核对项目归属、Git、执行线程、队列、指令状态与预算记录。对多文件业务变更须验证应用自身的发布标记或一致性规则。以只读权限启动恢复服务，按备份时状态读回任务。
4. 读回成功后，由恢复程序向 `MELDLOOP_BACKUP_VALIDATION_FILE` 指定的新文件写入一个 JSON 对象，包含 `project`、`scope` 和 `sha256` 三个字段。字段值分别取实际核实的项目 UUID、`live_read_only` 和传入密文的 SHA-256 小写十六进制摘要。每次验证使用新路径，回执与密钥仍由原命令保管。任一核对失败均应返回非零。按历史回执恢复时重复上述读回流程。

## 在恢复机选择并读回一份备份

从支持恢复回执的版本起，每轮云端取回并通过业务验证后，密钥目录里会出现 `<项目 UUID>-<快照 UUID>.receipt.json`，旁边是同名 `.key`。回执记录采集和验证时间、备份范围和密文 SHA-256。维护者可从服务本地状态文件的 `last_verified.snapshot_id` 查到最近成功的一轮，也可以从自己保管的回执选择历史轮次。旧版状态仍可查看采集时间。旧快照如需恢复，请使用当时单独留存的文件清单。

1. 在恢复机上准备 Python 3.11+ 与 `cryptography`，并准备适配当前项目的恢复程序、服务二进制和数据库。恢复程序负责在隔离环境内验证**包内项目与请求的项目一致**，读回业务记录并以退出码报告结果。仅能启动数据库不足以确认恢复成功。
2. 通过受信渠道取回所选回执和对应密钥。密钥文件应只允许当前账号读取。将 OneDrive 上同名 `.enc` 下载到独立的密文目录。保管好密钥和回执的独立副本，以便源机不可用时取回。
3. 在恢复机运行以下命令。`--receipt` 指向所选的完整回执文件，其他目录位置可与采集机不同。成功后标准输出包含项目、快照编号、密文摘要和本次读回时间。失败会返回非零退出码。

```sh
python3 scripts/lfp10_restore.py "$project_id" \
  --receipt "$trusted_receipt" --archives "$downloaded_archive_folder" \
  --keys "$private_key_folder" --restore "$restore_program"
```

## 桌面协调项目的按项目恢复

`desktop_coordination` 使用区分大小写的桌面项目 ID。采集器从共享 MySQL 的八张 InnoDB 表选择项目、成员及姓名、仓库、需求、评论、需求关联的会话 ID、协调检查。它保留检查的双方依据、模型结论、人工决定及两项分派 ID。项目 ID 与 UUIDv5 备份 ID 同时写入 v2 回执。桌面状态位于 `status/desktop/`。原有 UUID 项目继续使用 v1 回执。

1. 准备 Python 3.11+、`cryptography`、Git、MySQL 8 客户端，并为采集账号配置这八张表的 SELECT 权限。在权限为 `0600` 的 MySQL 客户端配置文件中填写连接。将其绝对路径放进 `MELDLOOP_MYSQL_DEFAULTS`，数据库名放进 `MELDLOOP_DESKTOP_DB`，必要时用 `MELDLOOP_MYSQL_BIN` 指定客户端。采集时保持表结构稳定。
2. 在 `MELDLOOP_DESKTOP_MAPPING` 指定的维护侧 JSON 文件中登记项目及仓库。例如 `{"project":"booking-team","root":"/srv/checkouts","repositories":{"booking-team-repo":"booking-team"}}`。维护者核对每个已登记仓库的归属。映射须覆盖该项目全部仓库，每个入口应为独立 Git 工作副本。仓库资料中的本地路径如已配置，须与映射相符。
3. 在原有维护命令上使用 `--scope desktop_coordination`，`--capture` 和 `--restore` 都指向本目录的可执行程序 `lfp10_desktop_snapshot.py`。备份期间保持 `MELDLOOP_DESKTOP_TARGET` 未设置，每轮在临时目录读回。服务商密钥、Git 配置、私聊正文和工具审批在这份协调恢复清单之外。Git 范围为 HEAD 可达历史及该提交已跟踪的普通文件在采集时的工作内容和删除状态。清单将新文件、其他分支、子模块和符号链接留给全工作区备份。实现接受的明文包上限为 64 MiB，Git 文件及包的原始数据合计上限为 32 MiB。
4. 使用 `lfp10_restore.py` 和选定回执执行恢复。设置 `MELDLOOP_DESKTOP_TARGET` 以保留结果，目标为私有父目录中的新目录。恢复端生成只读协调 SQLite、Git 历史及工作文件。维护者可以在独立目录检验历史状态。打开成员入口需要可用的当前授权库。
5. 在工作台服务上将 `MELDLOOP_DESKTOP_HISTORY_ROOT` 设置为维护者保管的私有目录，并将选定回执恢复到其 `<backup_id>` 子目录。Mac 客户端使用本安装数据目录下的 `recovery-history`。维护者应独占这组目录的写权限。成员从当前项目的「项目协调 Agent → 查看恢复副本」进入。每次展开均验证登录身份、历史与当前成员资格，以及当前可见检查、来源需求和分派需求。当前工作台读不到授权时拒绝返回副本。此入口展示协调记录，Git 和私有恢复文件由维护端管理。

## 协调分歧的关闭回执

桌面端沿用固定版本评审的对象库格式。维护者指定 `MELDLOOP_DESKTOP_REVIEW_REGISTRY`，Mac 工作台启动时识别本安装数据目录中的 `review-registry`。对象库的写权限属于受信构建服务。构建服务负责核实两项任务各自的实际 Git 修改，以及两个提交均已进入本次组合版本。对象库使用 `blobs` 和 `manifests` 两个目录，按内容的 SHA-256 取回。

单仓库协调样例的清单记录桌面项目 ID、仓库 ID、检查 ID、决策版本 1、按来源顺序排列的两个引用，以及以两项分派需求 ID 为键的 Git 提交。两份单项测试分别命名为 `task/<分派需求 ID>`，组合测试命名为 `fullstack`。每个检查引用同一个组合版本的指纹及其测试日志。负责人或维护者在「项目协调 Agent → 核对并关闭分歧」填入清单摘要确认。服务重新核对当前来源、两项分派、完成状态和评审结果，将操作者、时间、组合版本、两项提交和回执摘要一并记入协调决定。历史协调副本能保存这组引用，评审日志及构建产物由其对象库保管。

## 登录后按项目自动采集

`lfp10_launch_agent.py` 为已获准的单个项目生成 macOS 用户 LaunchAgent 配置。每次登录后启动一轮，用户会话存续期间默认每 30 分钟运行一轮。退出登录和关机时的空档计入恢复点的数据年龄。运行所需磁盘、数据库和个人 OneDrive 均需就绪。

```sh
umask 077
python3 scripts/lfp10_launch_agent.py "$project_id" --scope desktop_coordination \
  --python "$backup_python" --cloud "$private_onedrive_folder" --keys "$private_key_folder" \
  --status "$receipt_folder" --capture "$desktop_adapter" --restore "$desktop_adapter" \
  --mysql-defaults "$private_mysql_config" --mysql-bin "$mysql_path" \
  --database "$desktop_db" --mapping "$repository_map" > "$staged_plist"
plutil -lint "$staged_plist"
```

`$backup_python` 使用带 Foundation、cryptography 的 Python 3.11+ 绝对路径。请核对项目、同步目录、密钥目录和适配器。部署时将该文件装入登录用户的 `~/Library/LaunchAgents/<Label>.plist`，用 `launchctl bootstrap gui/$(id -u) <plist绝对路径>` 加载，随后按回执核验恢复点。用 `launchctl print gui/$(id -u)/<Label>` 查看上次退出状态。暂停并移除持久调度时先执行 `launchctl bootout gui/$(id -u)/<Label>`，再移出对应 plist。定时器触发以及退出码均需结合备份回执判读。

### 查看运行空档与可恢复的数据年龄

每轮在本地项目状态目录的 `<备份 ID>.attempts/` 写一份维护记录，包括开始、结束、成功或失败及当时的恢复点。进程异常退出时保留开始记录。部署升级后的第一份记录是这段观察的起点。管理员可运行下列命令查看成功、失败与尚无终态的轮次，最近恢复点的数据年龄，以及观察中最坏的数据年龄。首次得到恢复点前的时间没有可计算的数据年龄。长期记录和密钥分别保管。

```sh
python3 scripts/lfp10_backup_observation.py "$project_id" --desktop --status "$receipt_folder" --interval 1800
```

间隔达到两个配置周期会列出起止时间。用同一时段的系统休眠、挂载及 OneDrive 状态记录核对原因。登录调度的程序、MySQL 客户端和动态库应安装在该登录用户的后台进程可运行的位置。外置卷上的安装请在实际登录调度下验证一次。维护程序会在本轮取回密文、校验成功并读回业务数据后更新最近恢复点。

### 预览并执行桌面项目的 30 天保留清理

先用维护账号查看本项目的保留和过期编号。维护命令只读取当前项目的 v2 回执。归档目录与本地私有密钥目录可同时容纳多个项目。清理前须保持采集机时钟正确、目标目录已挂载，恢复适配器可用，并取消设置 `MELDLOOP_DESKTOP_TARGET`。

```sh
python3 scripts/lfp10_desktop_retention.py "$project_id" \
  --archives "$private_onedrive_folder" --keys "$private_key_folder" \
  --status "$receipt_folder" --restore "$desktop_adapter"
```

给同一命令加 `--apply` 执行所列删除。也可在生成已选项目的登录任务时加 `--expire-desktop`，每次备份成功后执行。默认只生成备份。清理按快照的采集时间计算，恰好 30 天的副本仍可用。清理器取得同一项目的写锁，在新的私有目录重新恢复最近验证点，校验待清理密文的摘要，再删除其 `.enc`、本地 `.key` 和本地回执。验证失败会停止清理。如果进程在删除途中退出，下次清理由 `.expiring.json` 继续。失败轮留下的无回执文件单独列入人工盘点。观察记录单独保留。

OneDrive 桌面客户端负责把同步目录中的删除传到云端。正式介质验收时，从另一设备核实云端删除和保留点下载，按账户策略核对回收站及另存的恢复材料。正式机器重启后登录，确认首份备份回执，再核对首个周期。

### 恢复已经关闭的分歧与固定评审

将维护侧项目映射 JSON 的 `review_registry` 设为受信评审库的绝对路径，或在采集进程设置 `MELDLOOP_DESKTOP_REVIEW_REGISTRY`。登录调度可直接读取映射。新版桌面备份从已关闭记录的评审回执出发，只打包该项目、该次决定与两项任务引用的清单、日志和固定产物。每个对象按 SHA-256 校验，多个引用共享一份对象。缺少已引用文件会使本轮失败，最近有效点仍可恢复。

使用原恢复命令选回执并发布私有只读副本。在「项目协调 Agent → 查看恢复副本 → 关闭依据」可查确认人、时间、两项任务提交、组合提交与评审回执。展开「核对恢复的测试结果」会重新核对当前成员权限，读取副本内的评审库，逐项验证清单与文件后展示测试结果。旧格式仍支持还原原协调记录，缺少固定评审文件时该入口提示更换恢复点。

在个人桌面客户端的项目协调页，固定版本评审会列出两项分派的完成情况。Owner 可从该处进入当前项目的「代码仓库」。本机受信构建程序使用 `scripts/fixed_review.py prepare`、`seal` 生成回执，将其清单和依赖对象发布到该安装数据目录的 `review-registry` 后重开客户端。修改任务状态后点击「刷新评审条件」。两项分派完成、项目已关联仓库、评审目录已接入时，负责人可输入回执并确认。服务端会再核对当前来源版本、仓库、两项任务以及同一版本的三项检查。

### 个人桌面工作树的待评审交付

在项目的「代码仓库」填写本机 Git 工作树根目录的绝对路径。个人客户端的平台管理员可登记该目录，留空分支会读取当前本地分支。项目与工作树的组合决定仓库 ID；同一组合再次登记会更新原仓库。远程仓库继续使用原来的 URL 入口。

受信构建侧先执行 `fixed_review.py prepare`，使用该固定输入运行两项测试和组合测试。构建描述另含 `worktree` 和 `branch`，`repository` 使用项目登记返回的 ID。执行 `fixed_review.py offer-local REGISTRY INPUT EVIDENCE` 时，维护工具核对工作树身份、主提交位于登记分支、两个任务提交均进入主提交，并检查三个通过的结果后发布。个人安装的 REGISTRY 为数据目录下的 `review-registry`。评审对象包含实际任务 ID、来源版本和测试日志的摘要。

交付人将两项实际需求绑定该仓库并提交为「评审中」。项目成员进入「项目协调 Agent」，展开「查看两项交付和同版测试」。负责人可逐项核实提交与测试记录，在需求详情确认完成两项后回到协调页刷新，复核回执并决定是否关闭分歧。

### 个人工作台的共享 Git 工作树

个人项目使用 `lfp10_personal_checkpoint.py` 作采集及恢复适配器。维护者在私有映射中指定本人桌面数据目录、已登记工作树和受信评审库，另设该项目独有的云端密文对象目录、本地对象密钥目录与空间预算。启动代理使用 `--personal-desktop --scope desktop_coordination --expire-desktop`。安装时将采集程序及依赖固定到维护目录。密钥、对象索引、映射和每点回执在本地分别保管，恢复时需要整个恢复材料目录。

采集器只从该工作树 HEAD 收集本地可达 Git 对象。保留浅克隆的真实边界、普通文件模式、仓库内符号链接、已跟踪文件的修改和删除。存在暂存新增、重命名或其他暂存改动时，本轮报错并保留上一有效点。未跟踪内容、其他分支专属对象、远程配置、Git hooks 和登录凭据不入云。工作树和索引在数据库取点前后均需一致。客户端运行时使用现有的私有数据库 socket；退出时短暂获取锁克隆 APFS 数据目录，立即释放后才在本机临时副本中查询已授权的表与字段。临时数据库在查询后删除。

首次上传经过 AES-256-GCM 加密的 Git 对象包及受信评审对象。新提交仅补充缺少的可达对象；各恢复点使用单独加密的项目状态清单，恢复验证读取其全部依赖。工作成员的私聊正文及模型连接不在协调数据投影内。已分派且有回执的版本保留待评审标识、两项 Issue、三组测试日志及来源版本，状态按当时情况还原。未完成的上传用本地密文重试。30 天清理保护仍被有效恢复点引用的代码对象；删除范围限于该项目已登记且过期的恢复材料。

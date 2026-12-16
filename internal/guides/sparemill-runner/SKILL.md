---
name: sparemill-runner
description: 帮员工管理本机的余力团队连接、设置自己保留的 CPU 和内存，或按本人意愿查看、开启及暂停共享。适用于贡献算力的电脑。
---

# 管理这台电脑的共享

**简体中文** · [English](https://github.com/rx1223/sparemill/blob/main/internal/guides/sparemill-runner/SKILL.en.md)

首次在 Mac 安装时，使用公司提供的 `sparemill-runner-macos-universal.pkg`。它在同一个安装向导中提供 Runner 和 Multipass，由员工或管理员在 macOS 安装器内授权。

以员工自己的本机账号操作。macOS 一体安装包的 CLI 位于 `/Applications/SpareMill Runner.app/Contents/MacOS/sparemill-runner`，使用时给路径加引号。Linux 解压后用 `./sparemill-runner`。下文的命令都作为参数传给这个程序。先执行 `status --json`，查看配对、资源预留和共享状态。CLI 会连接或启动本机程序，与桌面面板共用设置。通过 CLI 获取状态，避免读取可能含有设备凭据的状态文件。

## 管理团队连接

同一台 Runner 可以连接多个团队。每个管理端的管理员按仓库指定可接单设备，已配对设备也可能尚未加入对应的 Runner 池。先用 `--version` 和 `status --json` 核对版本和状态。按 `coordinator_url` 确认目标团队，操作时用该行的本地 `connections[].id`。保留现有账号、数据目录与设备配对。

- 加入另一个团队，用「团队连接 → 添加管理端…」或 `pair --add --url HTTPS_ADDRESS --name DEVICE_NAME --code-stdin`，按下方方式安全输入配对码。省略 `--add` 可能替换主连接。本机若正在共享，新团队可立即派单。定时暂停期间先等恢复，除非员工要求取消定时。
- 所有已启用团队共用本机资源额度和一套电源、空闲及时段策略。不要叠加各团队看到的可用资源。`connections[].active_leases` 显示各团队接单数，含准备和回收中的 VM。`connection switch --id TEAM_ID` 设置主连接，其他已启用团队仍可派单。
- 单独暂停或恢复某团队，用 `connection pause --id TEAM_ID` 或 `connection resume --id TEAM_ID`。全局 `start` 与 `pause` 控制本机共享。`activity=waiting_for_connection` 表示所有团队均已暂停。单独恢复一个团队时仍遵守本机全局暂停设置。
- 员工要求移除本机配对时才执行 `connection disconnect --id TEAM_ID`。若 `draining` 为真，等该团队的所有任务及 VM 回收结束，再用 `status --json` 确认已移除。重新加入需要新邀请。管理员可另行在对应管理端撤销该设备。

## 首次接入或调整预留

1. 员工首次接入时，使用 IT 给的 Coordinator 设备 API 的 HTTPS 地址和一次性配对码。已经与目标配对的设备可跳过此步。用 `pair --url HTTPS_ADDRESS --name DEVICE_NAME --code-stdin`，名称含空格时用引号。通过本地安全输入将配对码送入标准输入。若工具会记录输入，让员工在本机面板配对。凭据不得写入对话、命令参数或日志。
2. 按员工指定的额度执行 `reserve --cpu 4 --memory 8GiB`（示例）。数值代表留给员工自己的资源。运行中可保存新的预留量，从下一单生效。首次配对后保持暂停，除非员工同时要求开启。
3. 员工希望仅插电时接新任务，可在同一条 `reserve` 命令加 `--only-on-ac=true`，关闭用 `--only-on-ac=false`。省略该参数会沿用已有设置。再读 `status --json`，核实配对、预留量和 `only_on_ac`。员工已配对时也可使用本机面板调整这些设置。

## 调整并发和查看负载

- 默认同时运行 1 台 VM。员工要求同时运行 2 台时，沿用现有预留量，在 `reserve` 中加 `--max-runners 2`。所有团队共用 1 至 4 台的上限。调低上限会让已有任务继续完成，省略参数则保留原设置。实际并发还取决于 CPU、内存与磁盘余量。
- Runner 的各个连接自动共用一份关机模板，闲时只占磁盘。构建模板需要额外 20 GiB 可用空间。每个符合条件的任务按所需规格独立克隆。需要 Docker、申请内存小于 1 GiB、Actions Runner 版本不匹配或 Multipass 不支持克隆时，从全新的 Ubuntu 环境启动。希望空闲时释放全部 CPU 和内存的员工可保持预热池关闭。
- 预热池默认关闭。用户要求时保留已有预留值，在 `reserve` 加上 `--warm-pool 1`，设为 0 关闭，不能超过 `max_runners`。从开始预热起，每台占 1 个名额、2 vCPU、3 GiB 内存和 512 MiB 开销。用 `local_activity.warm_ready` 和 `local_activity.warm_vms` 单独报告已就绪和预热总数，不计入任务数。
- 执行 `status --json` 核对 `max_runners`。用 `local_activity.running_count` 报告运行中的 Runner 总数，用 `local_activity.elapsed_seconds` 报告其中运行最久的时长。计数为零时仍可能有 VM 在准备或回收。按整机报告剩余容量。
- Mac 返回 `vm_capacity` 时，说明 `additional` 是按 `example_cpu` 和 `example_memory_mib` 估算的本机容量，实际接单数可能不同。磁盘不足时，仅当 `disk_known` 为真才比较 `disk_free_mib` 与下一台 VM 所需的 `disk_required_gib`，注意换算单位。请勿删除文件。
- Docker 构建使用临时 VM 内的无根 Docker，宿主机无需安装 Docker。GitHub 缓存示例、可选的付费兜底和耗时估算由管理端提供。不要从本机活动推断任务详情或云端费用。

## 控制共享

- 员工明确选择**开始共享**时，执行 `start --json`，随后查询 `status --json`。首次用面板时，让员工将管理员发来的整行团队邀请直接粘贴到本机「团队邀请」输入框。员工愿意立即接单时选「配对并开始共享」，只想接入时选「仅配对」。设备名称和预留量已有默认值。如果配对成功而启动失败，保留该配对。`multipass_state=missing` 时引导员工使用面板里的官方安装入口或联系 IT，`access_denied` 时请管理员为员工的日常账号授权 Multipass，`unavailable` 时请 IT 检查服务及账号访问权限。完成后重试「开始共享」。
- 员工选择**暂停接单**时，执行 `pause --json`。已有任务会继续完成。如果员工要求等到电脑完全空闲，持续查询 `status --json`。状态为 `draining` 表示正在等待任务退出，直到 `paused` 才报告已暂停。遇到错误时报告实际状态。
- 员工要**查看状态**时，用 `state` 报告共享开关或执行阶段。`accepting` 表示已开启共享。看 `activity` 确认进度，`connecting` 表示正在连接，`waiting_for_capacity` 表示等待可用容量，`waiting_for_job` 表示正在轮询任务，`waiting_for_power` 表示正在等候外接电源，`waiting_for_disk` 表示 VM 存储卷空间不足或暂时无法检查。共享开启时会自动复查这些条件。无限期暂停由员工主动恢复。要求定时暂停时用 `pause --for 1h` 或 `pause --until tomorrow`，查看 `resume_at` 核对当地恢复时间。员工选择仅空闲或指定时段接单时，可在原有 reserve 命令上加 `--idle-only=true`、`--schedule weekdays@18:00-08:00`，分别用 `--idle-only=false` 和 `--schedule off` 关闭。可用 `message` 补充原因。若 `capacity_known` 为真，报告 `shareable_cpu` 和 `shareable_memory_mib`。例如已开启共享但可用 CPU 为零时，应告诉员工当前没有 CPU 可供任务使用。`capacity_known` 为假时说明本次未能测出余量。
- 员工需要 IT 协助时，执行 `diagnostics --json` 或使用面板里的「复制诊断信息」。用 `pairing_result` 核对本次运行中最近的配对结果；`invitation_rejected` 时请管理员重发邀请。`coordinator_state` 记录最近的设备心跳结果，`unreachable` 时核对公司内网或 VPN 连接。查看 `pairing_issue` 或 `connection_issue`，区分域名、端口、证书或访问权限问题。请管理员在 Coordinator 检查邀请中的 HTTPS 地址，Runner 无需配置转发。`access_denied` 时核对 Coordinator 的设备授权。仅交付这份脱敏诊断。
- 要解释某个排队 job，需有管理员提供或授权读取的 Coordinator 观测。将 `devices` 中该设备最近上报的架构、余量和时间，与 `queue` 中该 job 的标签、等待原因及仓库 VM 规格核对。仅有 Runner 状态时只报告本机所见。空闲设备可能正在等待匹配的任务。实际分配以 GitHub 上报的 runner 为准。

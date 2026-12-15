---
name: sparemill-admin
description: 用余力管理端（SpareMill Coordinator）管理 GitHub 连接、多个可信私库、Runner 池和设备邀请、诊断哪些 GitHub Actions job 在等，以及验收从派发到 VM 回收的全过程。适用于操作公司 Coordinator 的管理员。
---

# 管理余力

**简体中文** · [English](https://github.com/rx1223/sparemill/blob/main/internal/guides/sparemill-admin/SKILL.en.md)

以运行 Coordinator 的本机用户执行命令。Linux 解压后用 `./sparemill-coordinator`，macOS 用安装位置下的 `SpareMill Coordinator.app/Contents/MacOS/sparemill-coordinator`，路径包含空格时加引号。下文的命令都作为参数传给这个程序。先执行 `status --json` 核对仓库与 VM 规格。CLI 会连接或启动本机程序，与桌面面板共用设置。通过 CLI 获取状态，避免读取可能含有令牌的状态文件。

## 管理 GitHub 连接与仓库

先用 `--version` 和 `status --json` 确认版本与状态。管理端分别管理 GitHub 授权、仓库及设备接单范围。保留原账号、数据目录、设备配对和凭据。

- 管理 GitHub 授权时，按 `github_connections[].id` 核对账号、App 名称或 PAT、状态和关联仓库。用 `github verify --id GITHUB_ID` 检查授权。`github pause`、`github resume`、`github disconnect` 影响此连接下的所有仓库。仅在管理员要求从本机移除整条连接和所有相关仓库时才断开。
- 新增 App 时，打开「GitHub 连接 → 连接 GitHub」，选择浏览器已登录的个人账号或填写组织名。在私密终端运行 `github connect --personal` 或 `github connect --org ORGANIZATION` 也可生成短期设置链接。管理员在 GitHub 确认创建并勾选要授权的私库。管理端自动接收 App ID 和私钥，随后请单独确认要启用的仓库和 Runner 池。仅在要停止未完成的接入时使用 `github cancel`。设置链接、私钥及安装令牌不得放入聊天或日志。
- 用 `connection available --id GITHUB_ID --json` 查看已获授权的私库，按用户指定范围执行 `connection add --from GITHUB_ID --repo OWNER/NEW --repo OWNER/OTHER --pool none`。找不到目标时说明情况，不自行扩大授权。所有者可通过 `github reauthorize --id GITHUB_ID` 获取 GitHub 授权管理链接。新增 PAT 连接用 `connection add --repo OWNER/NEW --token-stdin`，令牌只用于该仓库。
- 管理单个仓库时，查看 `connections[].id`（完整的 `owner/repo`）、`github_id`、`pool_id`、`selected`、`paused`、`github_paused`、`draining` 及每个仓库的 `active_leases`。顶层的 `active_leases` 为所有仓库的合计。
- `connection switch --id OWNER/REPO` 切换面板和 CLI 共用的当前仓库，影响设置、队列、任务记录及验收。新增仓库也会改变当前选择。在派发、导出等仓库操作前核对 `connection_id`。切换后其他仓库照常运行。
- 单独暂停或恢复一个仓库，用 `connection pause --id OWNER/REPO` 或 `connection resume --id OWNER/REPO`。用户要求移除本机连接时才执行 `connection disconnect --id OWNER/REPO`。若显示 `draining`，需等任务和清理结束，再用 `status --json` 确认该行已移除。GitHub 授权及设备配对仍会保留。

## 连接已有 GitHub App 或更换私钥

- 可在「GitHub 连接 → 连接已有 GitHub App…」填写 App ID 或 Client ID，选择 PEM 文件。请确认目标账号和安装实例。请使用仅包含所需权限的专用 App。安装实例需授权至少一个可用私库，提供 Actions 和 Administration 读写权限，预览工作流时可加 Contents 只读权限。私钥可为所有安装实例授权，请只在可信管理端使用。
- 请管理员在本机选取文件，也可将私密文件或获授权的凭据工具输出直接送入 `github inspect --identifier APP_OR_CLIENT_ID --pem-stdin --json`。仅接受 UTF-8 编码、不超过 32 KiB 的 PEM 文件。不要把私钥放入聊天、日志、命令参数或输出中。检查只返回 App 信息和安装列表，不保存私钥。核对所有者和安装 ID，跳过已暂停的实例。
- 使用同一安全输入方式，执行 `github import --identifier APP_OR_CLIENT_ID --installation-id INSTALLATION_ID --pem-stdin`。一个安装实例对应一条连接，无需 PAT 或浏览器登录。通过状态核对 `github_connections[].id` 和 `key_storage`。按授权范围另行添加仓库及设备。
- 新私钥在 Mac 上存入钥匙串，在 Linux 上存入仅当前用户可读写的文件。Mac 钥匙串不可用时需先解决访问问题。用户要求把旧文件迁移至 Mac 钥匙串时，先检查 `keychain_available`，再执行 `github secure-key --id GITHUB_ID`。更换私钥时，等该连接的所有任务结束。若断开时旧私钥失效阻碍清理，仍可更换。用 `github replace-key --id GITHUB_ID --pem-stdin` 并验证结果。变更只影响本机的指定连接，其他安装实例可能仍在使用旧私钥，GitHub 端的撤销需另行决定。

## 分配 Runner 池

- 新仓库默认 `none`，等待分配设备池。升级前已连接的仓库沿用 `all`，包括今后新配对的设备。只按管理员指定的设备和仓库范围调整，不为清空队列自行扩大范围。
- 通过 `devices --json` 核对设备 ID，与状态中的 `pools[].devices` 对照。用 `pool create --name NAME --device DEVICE_ID` 创建设备池，逐台重复 `--device`。从 `pools[].id` 读取池 ID，再执行 `pool assign --repo OWNER/REPO --pool POOL_ID`。操作后核对 `connections[].pool_id` 及成员。
- `pool update --id POOL_ID --name NAME --device DEVICE_ID` 会替换全部成员。每台需要保留的设备都要提供一次 `--device`，明确清空时才使用 `--empty`。修改前确认所有受影响仓库。新接单和重试遵守更新后的范围，正在执行的任务可继续完成。只有未分配的池才能用 `pool delete --id POOL_ID` 删除。

## 配置与邀请

如需切换目标仓库已保存的凭据，可在 `configure` 中沿用现有 VM 规格并指定 `--auth app` 或 `--auth pat`。

- 首次使用 PAT 接入私库时，用 `configure --repo OWNER/REPO --cpu 2 --memory 3GiB --token-stdin`，将示例 VM 规格换成管理员选择的值。GitHub 令牌只授权该私库。Administration 需要读写权限。观察队列需要 Actions 读取权限，派发验收需要 Actions 读写权限。让授权的本地凭据工具直接将令牌送入标准输入。如果尚未创建令牌，让管理员在本机面板粘贴仓库地址，按是否需要一键验收打开相应的预填链接，在 GitHub 选择 Only select repositories 并勾选目标私库。没有安全的输入方式时，让管理员将令牌直接粘贴回本机面板。凭据不得写入对话、命令参数或日志。完成后用 `status --json` 核对结果。
- 管理员明确要求允许可信同仓 PR 时，在原有仓库配置命令中加 `--trusted-branches=true`，保留 VM 规格，用 `status --json` 核对 `trusted_branches`。确认原始发起人有写权限，PR 两端都属于当前仓库，目标为默认分支。其他分支的推送和手动运行还需要 Contents 读取权限，且必须是分支最新提交。检查工作流条件和队列原因，外部 Fork 不使用共享设备。
- 管理员要求开启失联重试时，先确认工作流及依赖任务都可从头重复执行。在原有 `configure` 命令后加 `--auto-retry-runner-loss=true`，保留现有仓库和 VM 规格，令牌需具备 Actions 读写权限。用 `--auto-retry-runner-loss=false` 关闭。省略此参数将保留现有设置，初始默认关闭。用 `status --json` 核对 `auto_retry_runner_loss`。
- 可在「邀请设备 → 检查地址」验证公司 HTTPS 地址是否转发到本机设备 API `127.0.0.1:8787`。管理端口 8786 仅供本机使用。Tailscale 可选，仅在获得明确授权后才在管理端电脑开启 Serve。检查从管理端发起，员工设备仍需有网络访问权限。
- 接入员工设备时，将 Coordinator 的设备 API HTTPS 地址交给员工。需要新邀请时运行 `invite`，用管理员指定的私密途径交付配对码。若工具会记录命令输出，让管理员改在本机面板生成并交付。配对码十分钟内可用一次，批量邀请用 `invite --count N` 或重复的 `--recipient NAME`（最多 50 份）。用 `invites --json` 查看领取状态，指定 `invite-reissue --id ID` 补发或 `invite-revoke --id ID` 撤销单份邀请。补发会输出新凭据，需沿用私密交付渠道。
- 管理员要求撤销某台设备时，用 `devices --json` 按名称及 ID 核对目标，执行 `revoke --id DEVICE_ID`，再查设备列表确认结果。

## 使用 GitHub 缓存与可选的 Docker

- 执行 `cache --json`，从 `recipes[].yaml` 选择 npm、pnpm、pip、Go 或 Docker BuildKit 示例。根据项目路径和工具版本调整后放在 checkout 之后。保留仅默认分支 push 时写入的条件。缓存保存在 GitHub，PR 也可能读取，避免缓存凭据、私有依赖或敏感镜像层。查看示例不会修改工作流。
- 经管理员同意，在当前仓库原有 `configure` 命令中加 `--docker=true`，用 `status --json` 核对 `docker`。需要支持该功能的 Runner。此仓库每台新 VM 都会准备无根 Docker 和 Buildx。不要挂载宿主机的套接字或共享目录。关闭用 `--docker=false`。
- 同一设备最多可并发运行 4 台 VM，具体上限由员工设置。判断能否接下一单时查看设备剩余容量。

## 为当前任务启用智能兜底

只用于已获准在默认虚拟机和付费 GitHub 托管 Linux 上运行的任务。路由本身也消耗托管分钟。确认所有可写提交状态的账号都可信。新建 App 时给 `github connect` 加 `--smart-fallback-permissions`。已有凭据需核对 Contents 只读、Commit statuses 读写权限。保留仓库和虚拟机设置，在原有 `configure` 命令上加 `--smart-fallback=true`。仓库变量兜底独立配置。

用 `status --json` 核对 `smart_fallback`。将 `smart_fallback_yaml` 或 `smart_fallback_matrix_yaml` 合并到已获准修改的工作流中，`slots` 应等于并行分片数（1–16）。保留原有限制、步骤和依赖，路由要等相同的前置依赖完成，之后不能再等待审批或并发额度。每个任务或并行矩阵各用独立路由和 `key`。不主动扩大可信分支范围。要让 PR 直接使用托管 Runner，设置 `allow-pr: false`。

同步更新路由版本和下游任务的 `runs-on`，保留轮次检查，避免单独重跑分片时复用旧标签。查看路由日志，确认每轮中每个分片只启动一次。交接后不要另启一份排队中的任务。恢复纯本地运行时，先移除路由和对应依赖，改回 `runs-on: sparemill`，再关闭智能兜底。

## 为后续任务启用 GitHub 托管兜底

本地任务沿用 `runs-on: sparemill`。兜底默认关闭。先确认管理员同意可能产生的费用，`default_arch` 已确定，默认 VM 不超过 2 CPU 和 8 GiB。App 或 PAT 需要仓库 Variables 读写权限。新建 App 时可在 `github connect --personal` 或 `github connect --org ORGANIZATION` 后加 `--variables-write`。

在原有 `configure` 命令中保留仓库和规格，加 `--hosted-fallback=true`。用 `status --json` 核对 `hosted_fallback`、`hosted.target` 和 `hosted.error`。仅对已授权且兼容两种环境的任务，原样使用 `hosted.runs_on` 表达式，保留分支和事件限制。

运行上述命令或在应用中点「验证并保存」，管理端会在仓库中自动创建缺失的 Actions 变量 `SPAREMILL_HOSTED`，先设为 `local`，之后自动维护。若已有值无法识别，管理端会提示冲突并保留原值。工作流只需读取该变量。可到 GitHub 仓库的「Settings → Secrets and variables → Actions → Variables」查看。请勿在此填写令牌。

```yaml
runs-on: ${{ vars.SPAREMILL_HOSTED == 'arm64' && 'ubuntu-24.04-arm' || vars.SPAREMILL_HOSTED == 'x64' && 'ubuntu-24.04' || 'sparemill' }}
```

本地没有符合条件的容量时，管理端会更新仓库变量。只有后续使用该表达式的工作流受影响，已排队或运行中的任务不会改派。管理端离线时，上次写入的付费路由可能继续生效。请在 GitHub 核对 `SPAREMILL_HOSTED`。关闭时使用 `--hosted-fallback=false`，确认变量为 `local` 后再撤销权限。

## 查队列

普通 job 使用 `runs-on: sparemill`，沿用仓库的架构设置和 VM 规格。用 `status --json` 的 `default_arch` 核对默认架构。管理员明确选择后，在原有 configure 命令中加 `--default-arch auto`、`--default-arch arm64` 或 `--default-arch x64`。选择 auto 后，ARM64 和 x64 都能接未固定架构的任务，包括只指定规格的任务。先确认工具和镜像兼容两种架构，分配后从任务记录核对实际架构。有明确原生架构要求时才选 `sparemill-arm64` 或 `sparemill-x64`。任务需要 4 vCPU 与 8 GiB 内存时写 `sparemill-4cpu-8gib`，同时要求 ARM64 时写 `sparemill-arm64-4cpu-8gib`。原有 `local-ci-arm64` 和 `local-ci-x64` 继续可用。

先检查 GitHub 连接状态及仓库的 Runner 池，确认哪些设备有权接单。运行 `queue --json`，按实际 job ID 或链接列出标签、架构、等待原因和本次队列采样时间 `observed_at`。用 `status --json` 读取仓库默认架构和 VM 规格。任务标签带规格时，以该 job 的 CPU 和内存要求为准，用 `devices --json` 核对设备状态、`last_seen`、架构和上报余量。只有近期上报 `available` 且 `capacity_known` 为真时，才将 CPU、内存与对应任务规格比较。员工已开启共享时仍可能在连接或等资源。设备状态未知时说明缺少近期观测，队列为空时说明本次采样未看到排队任务。即使规格匹配，也要等 GitHub 上报实际 runner 才能确认分配。

设备近期上报 `waiting_for_power` 时，员工已选择仅接通电源时接单。上报 `waiting_for_disk` 时，Runner 正在等 Multipass 所在卷有足够的可用空间。保留员工的设置，说明何时会自动重新检查。

## 查询任务记录或导出 CSV

运行 `jobs --json`，按 job ID 查找已匹配的 GitHub 任务、实际设备和 VM 删除时间。若 `unmatched_leases` 大于零，说明部分设备租约仍缺少可核对的任务身份。遇到 `identity_conflicts` 或同步警告时向管理员说明。空的耗时或删除时间表示缺少证据。向用户提供任务链接，分别报告 GitHub 结果和回收状态。

在原任务的 `retry_status` 和 `retry_detail` 查看失联重试的处理情况。首次运行确认因设备失联而中断后，Coordinator 可在另一台可用设备上请求从头重跑一次。核对新一次运行及其实际设备，再向管理员报告接手结果。

在 `jobs --json` 的 `insights` 查看等待、VM 准备和运行耗时的中位数。等待时间可能包含准备时间，两者不能相加。`estimated_remaining_seconds` 至少需要同一工作流、任务名和架构的 3 个成功样本。空值表示未知，零表示已达到历史中位耗时，任务仍可能在运行。

`savings.estimated_usd` 按近 30 天保留的本地运行时长估算 GitHub 托管标价。查看 `savings` 中的 `history_at_limit` 和 `excluded`。实际节省需结合账单、免费额度和本地成本。导出时将 `jobs --csv` 输出到管理员指定的文件。

## 验收

1. 确认目标私库默认分支已有配套的 `.github/workflows/smoke.yml`。可在面板点击「检查验收工作流」读取默认分支的状态。缺少时，维护者可从检查结果打开预填编辑器或复制模板；按仓库权限审阅并提交，合并到默认分支后再检查。
2. 用户要运行新测试时，执行 `smoke run --arch auto --wait --timeout 15m --json`。用户指定架构时用 `x64` 或 `arm64`。该操作会派发真实 GitHub workflow。仅查询进度用 `smoke status --json`。
3. 记录本次验收的标识和 GitHub 链接。等待超时后查询既有验收，核对标识后继续跟踪。分别报告 GitHub 结果和设备回收回执。只有 Coordinator 将该次验收标为全程通过时，才报告成功。若仍缺回执，说清缺少哪个阶段，并附可用的 run 或 job 链接。

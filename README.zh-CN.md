# <img src="docs/images/sparemill.svg" width="42" height="42" align="middle" alt=""> 余力（SpareMill）

[English](README.md) · **简体中文** · [产品介绍](https://rx1223.github.io/sparemill/zh/)

**用办公电脑的空闲资源运行 GitHub Actions。** 员工自己决定共享多少 CPU 和内存，也可以随时暂停接单。团队自托管的 **Coordinator** 将可信私库的任务分配给已配对设备。每台电脑上的 **Runner** 为每个任务新建 Ubuntu 24.04 虚拟机，结束后回收虚拟机和磁盘。

> [!NOTE]
> **[余力 v0.25.0](https://github.com/rx1223/sparemill/releases/tag/v0.25.0)** 新增本地与 GitHub Hosted 的成本和速度对比、设备健康提示，以及适合预热池的短窗口路由。

## Mac 快速上手

[下载应用](#下载) · [我收到了团队邀请](#员工怎样共享) · [我负责管理 CI](#管理员只需设置一次)

**[观看完整演示 · 1 分 52 秒](https://rx1223.github.io/sparemill/watch/zh/)** · [下载 MP4 · 9.9 MB](docs/videos/SpareMill-Quickstart-Zh.mp4?raw=1)

| 从这里开始 | 演示内容 |
| --- | --- |
| **[0:04](https://rx1223.github.io/sparemill/watch/zh/#t=4) · 管理员** | 连接 GitHub，选择仓库和 Runner 池，发送邀请。 |
| **[0:32](https://rx1223.github.io/sparemill/watch/zh/#t=32) · 员工** | 粘贴邀请，核对管理端地址，决定给自己保留多少资源。 |
| **[0:48](https://rx1223.github.io/sparemill/watch/zh/#t=48) · 第一个任务** | 填写 `runs-on: sparemill`，查看任务运行和虚拟机回收。 |
| **[1:02](https://rx1223.github.io/sparemill/watch/zh/#t=62) · 排查问题** | 查看磁盘空间，了解开启智能兜底后剩下的任务如何分配。 |
| **[1:20](https://rx1223.github.io/sparemill/watch/zh/#t=80) · 智能共享** | 让 Runner 根据本机负载调整可共享的资源。 |
| **[1:27](https://rx1223.github.io/sparemill/watch/zh/#t=87) · 智能调度** | 为仓库开启自动分配，设置每台虚拟机的最低 vCPU 数。 |
| **双机模拟** | 对比 [2 个任务（1:35）](https://rx1223.github.io/sparemill/watch/zh/#t=95) 和 [8 个任务（1:41）](https://rx1223.github.io/sparemill/watch/zh/#t=101)，看看哪些任务需要托管兜底。 |

视频使用示例数据。GitHub 授权和调度画面为示意，双机模拟展示资源分配，实际耗时取决于任务。

**原版短片 · 1 分 20 秒**　下方可直接播放。新增的智能共享和智能调度请看上方完整版。

https://github.com/user-attachments/assets/2286b068-5957-4d5b-b607-29842f5ee018

<details>
<summary>复制视频里的工作流</summary>

在已接入的私库中，将以下内容保存为 `.github/workflows/quick-check.yml`。提交到默认分支后，打开 **Actions → Quick check** 查看虚拟机的架构。这个简短示例会在每次推送时触发。长期使用时，请把触发范围限制在管理端允许的分支。

```yaml
name: Quick check
on: push

jobs:
  test:
    runs-on: sparemill
    steps:
      - run: uname -m
```

</details>

[管理多个仓库](#管理多个仓库) · [分配 Runner 池](#分配-runner-池) · [加入多个团队](#暂停共享切换团队或断开连接) · [GitHub 托管兜底](#可选的-github-托管兜底) · [缓存与任务分析](#缓存与任务分析)

## 下载

| 我想做什么 | macOS | Linux |
| --- | --- | --- |
| 拿到团队邀请后，[共享我的电脑](#员工怎样共享) | [余力共享端一体包 · .pkg](https://github.com/rx1223/sparemill/releases/download/v0.25.0/sparemill-runner-macos-universal.pkg) | [ARM64](https://github.com/rx1223/sparemill/releases/download/v0.25.0/sparemill-runner-linux-arm64.tar.gz) · [x64](https://github.com/rx1223/sparemill/releases/download/v0.25.0/sparemill-runner-linux-x64.tar.gz) |
| 在常开机上[连接仓库并邀请设备](#管理员只需设置一次) | [余力管理端 · .zip](https://github.com/rx1223/sparemill/releases/download/v0.25.0/sparemill-coordinator-macos-universal.zip) | [ARM64](https://github.com/rx1223/sparemill/releases/download/v0.25.0/sparemill-coordinator-linux-arm64.tar.gz) · [x64](https://github.com/rx1223/sparemill/releases/download/v0.25.0/sparemill-coordinator-linux-x64.tar.gz) |

> [!IMPORTANT]
> Mac 应用和安装包尚未使用 Apple Developer ID 签名，也未通过 Apple 公证。macOS 可能拦截下载的文件。请遵守公司的安装规定，并核对 [SHA-256 校验清单](https://github.com/rx1223/sparemill/releases/download/v0.25.0/SHA256SUMS.txt)。余力使用 Ed25519 单独签署 Mac 更新清单和压缩包。

在 macOS 14 或更高版本上，运行共享端安装包，或解压管理端并将应用拖到「应用程序」。从「应用程序」打开 **SpareMill Runner（余力共享端）** 或 **SpareMill Coordinator（余力管理端）**。访达中的名称跟随系统语言。关闭窗口后，可从菜单栏重新打开。

两个 Mac App 的界面默认使用英文，语言偏好各自保存。选择 **Settings → General → Language** 即可切换为简体中文。切换界面语言不会改变访达中的名称。

在 Linux 上，桌面启动器会在浏览器中打开控制面板。点击面板顶部的语言按钮即可切换语言。

<details>
<summary>升级已有安装</summary>

使用 v0.16.2 及以上版本的 Mac 可从应用内的[软件更新](#mac-软件自动更新)升级。更早版本或需要手动升级时，请下载上方安装包。先暂停接单，等当前任务完成后从菜单栏退出旧程序。先升级共享端，再升级管理端。沿用原系统账号和数据目录即可保留配对、仓库配置和资源预留。工作流可以继续使用 `local-ci-arm64` 和 `local-ci-x64` 标签。

</details>

### 登录 Mac 时自动打开

在共享端或管理端开启「通用 → 登录时打开」，下次登录 macOS 时就会自动启动该 App。两个 App 分别设置，默认都关闭。

想登录后直接接单，先将共享端与团队配对，再依次开启「登录时打开」和「登录后自动共享」。自动共享默认关闭，手动打开 App 不会触发。已暂停的团队会保持暂停，共享时段和资源上限仍然有效。

定时暂停会保留原定的恢复时间。如果暂停共享并选择手动恢复，「登录后自动共享」也会关闭。之后如需登录时自动接单，请重新开启该选项。

### Mac 软件自动更新

在任一 App 中选择「软件更新 → 检查更新」。配对前就能检查，无需登录 GitHub 或提供令牌。从 v0.19.0 开始，每次只请求一份 [GitHub Pages 静态清单](https://rx1223.github.io/sparemill/)，安装文件仍从 [GitHub Releases](https://github.com/rx1223/sparemill/releases) 下载。

- **从 Mac 版 v0.24.0 开始**　「检查更新」只查询新版。点「空闲时安装」后，Runner 暂停本机接单，Coordinator 暂停给所有仓库派单。各自的任务和清理工作完成后才会重启。「空闲时自动更新」沿用原有自动更新偏好。
- 自动更新默认关闭，每个 App 单独保留偏好。安装时如 macOS 需要管理员授权，请按系统提示操作。
- **检查时间**。开启自动检查时立即检查一次。之后每次启动先随机等待 15–120 秒，后续间隔为 6 小时至 6 小时 30 分钟。「软件更新」显示本地时间。遇到限流时，应用会按服务器给出的时间再随机多等片刻，未给出时间则逐步延长间隔。重开应用仍会保留等待时间。关闭自动检查后，界面只提示何时可以再次手动检查。
- **v0.17.0 及更早版本**仍需手动重启一次。看到新版已准备好的提示后，等任务完成，从菜单栏退出 App，再从「应用程序」重新打开。只关闭窗口会让 App 继续在后台运行。重新打开后，App 会等旧版后台服务空闲再切换版本。如果升级前正在共享，请在升级后重新开启共享。
- **v0.18.0 至 v0.23.0** 的手动和自动检查都可能触发更新。共享端会暂停在本机接新任务，管理端会暂停分配所有仓库的新任务。两个 App 都会等各自的任务和虚拟机清理工作全部完成后再重启。
- **从 v0.20.0 开始**，资源或仓库设置有未保存的修改时，自动重启会暂缓，关闭窗口后也一样。保存或还原后，应用会重新检查是否空闲。
- **从 v0.21.0 开始**，新版下载并验证通过后，屏幕右下角会弹出更新提醒。App 空闲后开始 20 秒倒计时，可点「立即更新」跳过倒计时，或点「稍后」推迟重启。
- **需要继续接单时**，点提醒中的「稍后」或「软件更新」中的「推迟重启」。方便时再点「软件更新 → 空闲时重启」。这只影响本次更新。如果手动退出，已准备好的更新仍可在退出时安装，需要自行重新打开 App。
- **自动重启成功后**，原来开启共享的设备会恢复共享，原来暂停的设备继续暂停，定时暂停仍按原定时间结束。配对、资源预留和仓库配置都会保留。

可在「软件更新」中确认「已安装版本」。Multipass 单独维护，Linux 程序使用上方下载包升级。

## 员工怎样共享

1. **安装 Runner。** macOS 14 或以上的 Apple 芯片与 Intel Mac 使用同一个员工安装包。双击安装并完成一次管理员授权，再从「应用程序」打开 **余力共享端**（SpareMill Runner）。安装包已包含创建虚拟机所需的 Multipass。Linux 用户解压对应架构的包并打开 `start-runner`。主机需要 Multipass 和硬件虚拟化支持。
2. **加入团队。** 连上公司内网或 VPN，在「团队邀请」中粘贴管理员发来的整行邀请，核对显示的目标主机。想现在接单就选「配对并开始共享」，想以后再开就选「仅配对」。
3. **需要用电脑时暂停。** 在 Mac App 中选择「暂停共享」并设置时长，浏览器面板中选择「暂停接新任务」。正在运行的任务会正常完成并回收 VM。关闭面板后，Runner 会继续在后台共享。退出 Runner 会中断当前任务。重启程序后仍会保留定时暂停的恢复时间。若选择手动恢复，程序会一直暂停到你再次开启共享。

**在 Mac 上**，可在「团队连接」点「粘贴邀请」。重新连上 VPN 后团队仍显示离线，可点「检查连接」。在「资源与时段」调整留给自己的资源，再点「保存更改」。临时切到其他页面会保留草稿。想短暂停止接单时，可从菜单栏选择「暂停 15 分钟」，已接的任务会继续完成。

### 智能共享

从 v0.22.0 起，在共享端选择「资源与时段 → 共享模式 → 智能」，点「保存更改」即可开启。默认保留固定模式，无需修改工作流。共享期间，「本机容量」显示共享上限、当前余量和调整原因，管理端的「设备与邀请」也会显示这些信息。

共享端每 3 秒采样一次。有人操作电脑、CPU 繁忙或内存紧张时，会减少可接新任务的资源。CPU 持续高负载、严重内存压力、交换空间用量快速上升或 Mac 过热时，会暂停接新任务，等负载稳定 15 秒后再恢复。读数缺失或过期时也会暂缓接单，直到取得有效数据。正在运行的任务保留原有的 VM 配置并继续续约，仍会与本机应用共用硬件。

所有团队和预热虚拟机共用一份额度。Mac 只对能确认归属的虚拟机抵扣已计入系统负载的 CPU 和驻留内存，无法识别时按本机负载保守处理。Linux 会检测 CPU、交换空间及系统支持的内存压力指标。原始采样数据留在本机，启用的管理端只收到上限、可用额度及简短原因。

使用 CLI 时，在原有 `reserve` 命令中保留 CPU 和内存预留值，加上 `--smart-sharing=true` 或 `--smart-sharing=false`。共享期间可用 `status --json` 查看 `sharing`。

### 接到任务后再启动虚拟机

**默认关闭预热池，接到任务后才启动虚拟机。** Runner 空闲时只保留一份已关机的 Ubuntu 24.04 模板。模板只占磁盘空间，不占 CPU、内存或并发名额。本机 Runner 的所有连接共用这份模板，无需修改工作流。

首个符合条件的任务会构建模板，下载并校验 GitHub Actions Runner、Node.js 22.23.4 和 pnpm 10.16.1。Runner 为每个任务单独克隆 VM，在开机前按任务要求分配 CPU 和内存。例如，团队 A 的 2 vCPU、3 GiB 任务和团队 B 的 4 vCPU、8 GiB 任务可以使用同一份模板。接单时仍需有足够的共享额度。

Runner 核验克隆机后才传入一次性凭据，任务结束后删除该 VM 和磁盘。模板始终不含 GitHub 凭据和仓库文件。模板满 7 天或构建配置变化后，Runner 会在下次符合条件时重建。

需要 Docker、申请内存小于 1 GiB 或需要其他版本 Actions Runner 的任务会从全新的 Ubuntu 环境启动。Multipass 不支持克隆或磁盘只够启动任务 VM 时，也可以走这条路径。请在工作流中保留安装所需工具和版本的步骤。

### 为下一个任务预热虚拟机

在专门跑 CI 的电脑上，可以把 **资源与时段 → 预热池** 设为 **1**，提前启动一台 VM，供 2 vCPU、3 GiB 且无需 Docker 的任务使用。设回 **0** 后，空闲时只保留关机模板。

- 每台 VM 从开始准备起就占用 **1 个并发名额、2 个 vCPU 和 3 GiB 内存**，另计 512 MiB 虚拟化开销。两台共需 4 个 vCPU 和 7 GiB 内存。所有团队共用一个预热池。匹配的任务沿用就绪 VM 的并发名额，其他规格的任务仍可按需克隆模板。
- 预热遵守共享时段、插电和空闲限制。未接单的 VM 在 4 小时后回收。暂停共享会释放空闲 VM，正在执行的任务可以跑完。
- 使用 CLI 时，沿用现有的 CPU 和内存预留值，在 `reserve` 加上 `--warm-pool 1`。目标数量 `warm_pool` 不能超过 `max_runners`。在 `status --json` 中，`local_activity.warm_ready` 表示已就绪的 VM 数，`local_activity.warm_vms` 还包括准备中的 VM。两者均与运行中的任务分开计数。

### 为什么还有资源却开不了下一台虚拟机？

在 Mac 上打开「概览 → 本机容量」。「还可开启」按已保存的上限和每台 2 核、3 GiB 估算。实际能接多少任务还取决于任务规格、供电、空闲时间和共享时段。

| 本机已有虚拟机数，含准备和回收中的虚拟机 | 0 | 1 | 2 | 3 |
| --- | ---: | ---: | ---: | ---: |
| 再开一台时 Multipass 存储卷需要的可用空间 | 25 GiB | 45 GiB | 65 GiB | 85 GiB |

构建模板时需在表中数值的基础上多留 20 GiB，因此没有运行中的 VM 时首次构建需有 45 GiB 可用空间。复用已有的关机模板时按上表计算。

例如，已有两台虚拟机在运行，CPU 还可分享 2 核，内存还可分享 11.5 GiB。如果磁盘只剩 40 GiB，离第三台所需的 65 GiB 还差 25 GiB。共享端会按每台虚拟机最多 20 GiB 的磁盘增长空间计算，另为本机保留 5 GiB。任务结束后会自动复查，也可以点「打开储存空间设置…」查看磁盘占用。

### 暂停共享、切换团队或断开连接

在 Mac 或浏览器面板打开「团队连接」。所有启用的团队共用本机的一份 CPU 和内存额度，以及同一套电源策略和共享时段。共享端轮流向各团队接单。「资源与时段 → 并发虚拟机上限」默认是 1，升级后也保持单并发。可调到 4，调低上限会让现有任务继续完成。例如两个团队都看到可用 4 vCPU、8 GiB，指的是同一份资源。

| 要做什么 | 在 Mac 上操作 |
| --- | --- |
| 加入其他团队 | 点「添加管理端…」，粘贴完整邀请并核对主机，原有配对会保留。若已开启共享，新团队可立即派单。请先等定时暂停结束。改为无限期暂停也会关闭「登录后自动共享」。 |
| 暂停一个团队 | 点对应地址旁的「暂停」。点击「恢复」后，本机开启共享时该团队就能派单。要暂停所有团队，请用「概览 → 暂停共享」。 |
| 切换主连接 | 点「设为主连接」。其他已启用的团队仍能派单，当前任务继续由原管理端负责。 |
| 退出一个团队 | 选择「… → 断开连接…」并确认。共享端停止从这个团队接新任务，等现有任务和清理工作结束后移除本机配对。重新加入需要新邀请。 |
| 修复配对 | 从 v0.24.0 开始，只需暂停对应团队，等清理完成后点「重新配对…」，使用新邀请，准备好时点「恢复」。其他团队可继续接单。使用 v0.23.0 时，先将该团队设为主连接，暂停本机共享，等清理完成后点「重新配对主连接…」。 |

**单独撤销远端授权。** 撤销可能中断该管理端所有仓库在此设备上运行的任务。如果是计划下线，请先在共享端暂停共享，等清理完成后，再到原管理端打开「设备与邀请 → … → 撤销设备访问…」并确认。重新加入需要新邀请。

![Runner 的团队连接面板，显示已隐藏的邀请、目标主机以及两种配对选项](docs/images/runner-invitation-zh.png)

*邀请预览会显示这台电脑即将连接的 Coordinator 主机。*

<details>
<summary>资源预留、Multipass 与配对故障</summary>

**本机运行状态。** Runner 概览和 Mac 菜单会显示本机正在运行的临时 Runner 数量、已运行时长和分配给 VM 的 vCPU 与内存。资源显示所有连接的分配总量。计时从仍在运行的最早一台临时 Runner 启动开始，包含等待 GitHub 分配的时间。CLI 的 `status --json` 也可查看 `local_activity`。这组统计不含仓库名、任务详情或日志。

在 Mac 上可随时打开「资源与时段」调整额度。执行中保存的新 CPU 和内存预留从下一单生效，当前 VM 按已分配的规格完成。默认给员工保留约一半逻辑 CPU 和内存，并为每台 VM 另留 512 MiB。一台 16 GiB 电脑若给员工保留 10 GiB，VM 最多可用 5.5 GiB。当前可用内存不足时额度会下降。vCPU 上限决定这个任务的 VM 最多能用几个虚拟 CPU。前台程序与 VM 仍共用物理处理器。

可选「仅接通电源时接新任务」。可要求电脑连续空闲 15 分钟，并限制每天或工作日可接单的时段。按员工电脑的当地时间计算，跨午夜时段归入开始日。Mac 按距上次输入的时长判断，Linux 采用本地图形桌面向系统报告的空闲状态；无法读取时会继续等待。员工回到电脑前，当前任务继续完成。

Mac 一体包内含 Multipass 1.17.2，组件可离线安装。检测到现有完整的 Multipass 环境时会复用。第一个任务需要联网获取 Ubuntu 镜像和依赖。使用独立 Runner ZIP 或 Linux 包时，若缺少 Multipass，面板会给出官方下载入口。员工日常使用的账号需获准访问本机服务。[Multipass 本机账号授权](https://canonical.com/multipass/docs/latest/explanation/authentication/)

管理员若分开发送地址和配对码，在 Mac 的「连接选项」或浏览器面板的单独配对码设置中填写地址即可。设备名可以保留默认值。邀请过期时，请管理员重发。如果配对后的环境检测失败，程序会保留配对。按提示处理后点击「开始共享」重试。展开「给 IT 的诊断信息」可复制配对、网络和资源状态，诊断会排除名称、地址、邀请和凭据。

</details>

## 管理员只需设置一次

1. **连接 GitHub。** 在 Mac 上打开「余力管理端 → GitHub 连接」。在 Linux 上运行 `start-coordinator`，打开「GitHub 连接」。可[创建 GitHub App](#使用-github-app-连接)、[连接已有 App](#连接已有-github-app)，也可使用[细粒度个人访问令牌（PAT）](#使用-pat-连接)。
2. **选择私库。** 可在[仓库](#管理多个仓库)中添加已获 GitHub App 授权的私库。使用 PAT 时，每个令牌连接一个仓库。检查各仓库的 VM 规格，初始默认值为 2 vCPU 和 3072 MiB 内存。
3. **邀请团队设备。** 在 Mac 上打开「设备与邀请 → 邀请设备…」，在浏览器面板中打开「邀请员工设备」。填写公司内网或 VPN 能访问的设备 API HTTPS 地址。使用 Tailscale 的团队也可以直接配置 Serve 或检测已有地址。输入人数（1–50），或每行填写一位同事的名称。将每份邀请私下发给对应的同事。每份邀请在 10 分钟内限用一次，重启管理端后仍保留原有效期。可单独补发或撤销邀请，也可逐台撤销已配对设备。
4. **允许设备接单。** [分配 Runner 池](#分配-runner-池)。新仓库默认为「无设备」，升级前已连接的仓库保留「所有设备」的接单范围。

**在 Mac 上确认接单能力。** 选中仓库，打开「概览 → 满足默认任务规格的设备」。开启智能调度后，「满足最低规格的设备」统计指定 Runner 池中能接最低规格任务的设备数。一台设备可能运行多台虚拟机。数量为零时，先看下方原因，再到「设备与邀请」逐台查看。在「任务」可按工作流、设备、任务 ID 或结果搜索。修改仓库设置后，先点「验证并保存」再切换仓库。

<details>
<summary>配置公司网络地址，或在同一台电脑试跑</summary>

在同一台 Mac 上使用两个程序时，可在「设备与邀请 → 邀请设备… → 这台 Mac」生成本机回环邀请。在浏览器面板中展开「同机试跑或仅生成配对码」并选择「生成同机试跑邀请」。

**公司内网或 VPN**。为 Coordinator 准备一个内网 HTTPS 地址，例如 `https://ci.example.com`。管理端电脑上的 HTTPS 代理应转发到 `http://127.0.0.1:8787`，保留请求头和响应头，并且只允许获准的设备访问。管理面板端口 8786 仅限本机使用。Runner 只需要能访问的设备地址和配对码，完整邀请已包含两者。

**检查地址**。点击「检查地址」即可测试 HTTPS 转发。生成或补发带地址的邀请前，Coordinator 会自动再检查一次。检查通过实际配对接口发送一次性验证请求，无需传递配对码或设备凭据。检查失败会保留原邀请。检查由管理端发起，员工设备的域名解析和网络权限可能不同。如果代理仅允许员工设备访问，可选择「仅配对码」，另行发送已核实的地址。

**可选的 Tailscale 配置**。在运行 Coordinator 的电脑上展开「使用已安装的 Tailscale（可选）」。选「检测 Tailscale 地址」读取现有转发，或点「配置 Serve…」确认开启持久的内网 HTTPS 转发。余力调用[已安装的 Tailscale App](https://tailscale.com/docs/reference/tailscale-cli?tab=macos)，依次尝试 8443 和 10000，只转发设备 API，保留现有映射，不开启 Funnel。若有提示，请由团队管理员启用 MagicDNS 和 HTTPS。证书公开日志可能包含本机域名。首次签发后可稍等片刻再检查地址。给员工的邀请应包含完整的 `.ts.net` 地址和对应端口。Runner 端无需配置 Serve。[Tailscale Serve 文档](https://tailscale.com/docs/reference/tailscale-cli/serve)

`No serve config` 表示当前电脑没有配置 Serve，请在运行 Coordinator 的电脑上确认。公司已有 HTTPS 代理时直接填写其地址即可。

</details>

### 管理多个仓库

「GitHub 连接」管理各个 GitHub App 或 PAT 的授权。「仓库」管理各私库的队列、设置和接单设备范围。

1. **添加多个应用。** 在「GitHub 连接」中选择「连接 GitHub」或「连接已有 GitHub App…」。每条连接对应一个安装实例，无需先配置 PAT。点击「验证连接」检查授权。暂停 GitHub 连接会让关联仓库停止派发新任务。断开连接时，管理端等待任务和清理结束后从本机移除这些仓库，保留设备配对和 GitHub 端的授权。
2. **选择仓库。** 在 Mac 上打开「仓库 → 添加仓库…」，选择 GitHub 连接。在浏览器面板中，展开对应应用的「添加仓库」，点击「列出已获授权的私库」。勾选希望接入的可信私库并选择 Runner 池。管理端验证通过后才会整批添加。若缺少目标仓库，请与仓库所有者在 GitHub 检查应用的授权范围并刷新列表。
3. **单独控制仓库。** 点击「切换」查看所选仓库的设置、队列、任务记录及验收状态。此选择也影响 CLI，其他仓库照常运行。仓库旁的「暂停」「恢复」「断开连接…」仅对当前行的仓库生效。

### 分配 Runner 池

在「Runner 池」中创建设备池，勾选已配对设备并保存，再为目标仓库分配设备池。在浏览器里可直接在「仓库」中选择对应的池并点击「应用设备池」。多个仓库可共用一个池，一台设备也可加入多个池。例如，为 `acme/web` 指定一个仅含两台设计团队 Mac 的池后，该仓库的新任务只会在这两台 Mac 上运行。

- 选择「无设备」或成员为空的池时，新任务会继续排队。「所有设备」包括今后新配对的设备。
- 修改成员会影响后续派单和重试，正在执行的任务会正常完成并清理。删除池前请先为使用它的仓库重新指定设备范围。从池中移除设备不会解除配对。
- 工作流仍用 `runs-on: sparemill`。管理端负责筛选池内设备，接单设备还需要满足架构和 CPU、内存要求。

### 使用 GitHub App 连接

在「GitHub 连接」中可以直接打开 GitHub 选择仓库，无需预填仓库地址。请用有权为目标账号创建和安装私有 GitHub App 的账号登录 GitHub。管理端会自动接收 App ID 和私钥。已有 PEM 私钥时可[连接已有 App](#连接已有-github-app)。

1. 在 Mac 上打开「GitHub 连接 → 连接 GitHub」。选择「个人账号」会使用浏览器当前登录的账号。选择「组织」时只需填写组织名，例如组织地址为 `github.com/acme` 时填 `acme`。如需预览工作流，可勾选 Contents 只读权限。点击「前往 GitHub」。在浏览器面板中，先选择账号类型，再点击「连接 GitHub」。 只有计划使用[仓库变量兜底](#可选的-github-托管兜底)时，才需要勾选 Variables 读写权限。
2. GitHub 页面已预填应用名称。如果 GitHub 要求确认访问权限，请按提示确认。核对仓库所有者和权限，再点击 **Create GitHub App** 为该组织或账号创建应用。管理端使用 **Administration** 读写权限注册临时 Runner，使用 **Actions** 读写权限查询队列、发起验收和重试任务。**Metadata** 为只读。
3. 在 GitHub 选择 **Only select repositories**，勾选要授权的可信私库，点击 **Install**。
4. 回到管理端，验证后会自动打开可用私库列表。勾选需要启用的仓库，选择 Runner 池并确认。仅完成 GitHub 授权不会自动启用任何仓库。中途关闭安装页时可点「继续安装」。关闭列表后也可点击对应连接旁的[添加仓库](#管理多个仓库)。

**浏览器连接。** 管理端主动向 GitHub 查询，无需向公网开放回调端口。请在运行管理端的电脑上使用浏览器，确保 GitHub 能跳转回 `127.0.0.1:8786`。如果管理端没有桌面，请通过 SSH 将该端口转发至管理员电脑的同一本地端口，再使用程序输出的私密会话地址。

### 连接已有 GitHub App

团队已经安装 GitHub App 时，无需 PAT、浏览器登录或重新创建 App。请确认所选安装实例可访问至少一个未归档的可用私库，且具备 **Actions** 和 **Administration** 读写权限。预览工作流还需要 **Contents** 只读权限。

> [!IMPORTANT]
> 请使用专用 App，只授予上述所需权限。私钥可为该 App 的**所有安装实例**授权。请只在可信管理端使用。私钥内容不要放入聊天、命令参数或日志。

请让有权管理该 App 的人[生成私钥](https://docs.github.com/en/apps/creating-github-apps/authenticating-with-a-github-app/managing-private-keys-for-github-apps)，通过公司的密钥管理工具安全交付。仅有仓库安装权限的人可能无法生成私钥。导入时会保留你选择的原始 PEM 文件。管理端会为每个选定的仓库单独申请 CI 令牌，最多只申请 Contents 只读权限。

1. 在「GitHub 连接」中选择「连接已有 GitHub App…」，填写应用设置中的数字 **App ID** 或 **Client ID**。
2. 选择 UTF-8 编码、不超过 32 KiB 的 PEM 私钥文件，点击「检查安装实例」。管理端验证应用并列出安装实例，此时不会保存私钥。
3. 核对应用，选择目标账号或组织，点击「连接」。已暂停的安装实例不可用。要接入另一安装实例，请另加一条连接。
4. [添加私库](#管理多个仓库)并[分配 Runner 池](#分配-runner-池)。导入安装实例后，只有另行选择的仓库才会接入。

终端操作时，请先[设置 `coord` 路径](#找到-cli-与-skill)，再通过标准输入提供 PEM 文件。请把示例 ID 和路径换成自己的值，核对返回的账号后再导入。仅有一个安装实例时可省略 `--installation-id`。

```sh
"$coord" github inspect --identifier 123456 --pem-stdin --json < "$HOME/private/team-app.pem"
"$coord" github import --identifier 123456 --installation-id 789012 --pem-stdin < "$HOME/private/team-app.pem"
"$coord" status --json
```

### 保存或更换 App 私钥

「GitHub 连接」显示每把私钥的保存位置。CLI 可用 `status --json` 查看 `github_connections[].key_storage` 与 `keychain_available`。管理端自动续期安装令牌，员工共享端只接收单次任务的注册配置。

- **Mac** 新建或导入的私钥存入 macOS 钥匙串，钥匙串不可用时会停止保存。请沿用同一账号及数据目录。升级时原有私钥文件会保留，连接空闲时可选择「移至钥匙串…」，或运行 `"$coord" github secure-key --id GITHUB_ID`。
- **Linux** 将密钥保存在管理端数据目录的 `github-app-keys/` 中，目录权限为 `0700`，文件权限为 `0600`。请保护好本机账号及磁盘。
- **更换私钥** 仅影响本机的指定连接。请等待该连接下的任务结束。若断开过程中因旧私钥失效而无法完成清理，仍可更换私钥以继续清理。选择「更换私钥…」，或运行 `"$coord" github replace-key --id GITHUB_ID --pem-stdin < "$HOME/private/new-key.pem"`。连接 ID 取自 `github_connections[].id`。更换后请验证连接。其他连接可能仍使用旧私钥，需要撤销时由管理员另行在 GitHub 操作。

### 使用 PAT 连接

在 Mac 上打开「GitHub 连接 → 添加个人访问令牌…」，填写私库并点击「在 GitHub 创建令牌」。粘贴令牌，选择 Runner 池，点击「验证并连接」。每个 PAT 单独用于一个仓库。

1. 在浏览器里，首次连接可点击「使用个人访问令牌连接」，在仓库设置中展开「个人访问令牌（PAT）」。选择仅用于日常接单的令牌（**Actions** 只读），或用于接单、一键验收和自动重试的令牌（**Actions** 读写）。两个链接都会预填仓库所有者和注册临时 Runner 所需的 **Administration** 读写权限。
2. 在 GitHub 确认 **Resource owner**，选择 **Only select repositories**，只勾选刚才填写的私库。确认有效期后点击 **Generate token**。若显示 **Pending**，请组织管理员批准。
3. 将 PAT 粘贴到管理端的「GitHub 令牌」栏，点击「验证并保存」。保存时验证读取权限，首次注册 Runner 和派发工作流时分别用到对应的写权限。

### 切换已保存的凭据

等运行中的任务结束，在仓库设置的「认证方式」中选择 **GitHub App** 或 **Personal access token (PAT)**，再验证并保存。连接 GitHub App 后，管理端会保留原有 PAT。若应用失去仓库访问权限，管理端不会自动切回 PAT。

通过 CLI 切换时，在原有 `configure` 命令中加上 `--auth app` 或 `--auth pat`。通过 `status --json` 的 `auth_mode` 字段可查看当前方式。

### 接入自己的第一个 CI

在 Mac 上选择「仓库 → 查看仓库工作流…」，在浏览器面板中点「接入自己的 CI」。选工作流，展开要迁移的 job。普通 job 的建议行使用 `sparemill`。原工作流明确选择 ARM 设备或含有可识别的本机架构检查时，页面会建议保留该架构。复制建议行，打开 GitHub 对应行审阅并提交。涉及跨架构、Docker、sudo、Xcode 或动态配置时，页面提示需要核对的依赖。第三方 Action 内部的工具要求需要自行确认。

默认情况下，建议行只将默认分支的推送和手动运行交给余力。开启可信分支后，请核对建议行新增的分支和 PR 触发条件。

列出工作流使用 Actions 读取权限。配置 GitHub App 或 PAT 时可勾选 Contents 只读，以便自动预览文件。也可直接粘贴 YAML 到本机分析。配置的提交由管理员在 GitHub 完成。[GitHub 文件读取权限](https://docs.github.com/en/rest/repos/contents#get-repository-content)

排队原因旁会显示相应操作：检查对应工作流、查看该架构的设备，或进入带架构提示的邀请页面。

### 可选的 GitHub 托管兜底

只在团队设备上运行时，继续用 `runs-on: sparemill` 即可。原有架构、规格和 `local-ci-*` 标签都兼容。普通任务如需在本地没有可用设备时使用 GitHub 托管 Linux，可按仓库和任务分别开启。

#### 智能兜底

适用于既能在仓库默认虚拟机上运行，也能在 `ubuntu-latest` 上运行的测试。GitHub 先运行一个很小的路由任务，默认最多等 120 秒。管理端离线、PR 不符合条件或本地 Runner 未能及时就绪时，测试就交给 `ubuntu-latest`。路由和托管测试都可能消耗付费分钟。无需设置 `SPAREMILL_HOSTED`。

1. 给管理端的 GitHub App 或细粒度 PAT 授予私库的 **Contents 只读**和 [**Commit statuses 读写**](https://docs.github.com/en/rest/commits/statuses)权限。已有 App 需要批准安装权限变更。只在信任所有能写提交状态的账号时开启。路由状态仅用于传递准备进度，合并前仍应要求实际测试通过。
2. 进入「仓库 → 智能兜底」，开启后点「验证并保存」。希望本地执行 PR 时先了解[可信分支和 PR](#可信分支和-pr)。如果所有 PR 都应直接走 GitHub，给 `route` 加上 `with: { allow-pr: false }`。未开启可信分支时，生成的示例会自动带上这一项。更改策略后请重新复制示例。
3. 从管理端复制示例。在已有 `jobs` 下新增 `route`，把它加入测试任务的 `needs`，替换该任务的 `runs-on`。保留任务 ID、权限、触发条件和步骤。已有前置依赖时，让 `route` 也等这些依赖完成，确保路由紧挨着测试执行。

```yaml
jobs:
  route:
    permissions:
      actions: read
      statuses: read
    uses: rx1223/sparemill/.github/workflows/route.yml@a071bd27a8da936687f973283ee004f6830c25c0
  test:
    needs: route
    runs-on: ${{ needs.route.result == 'success' && needs.route.outputs.attempt == github.run_attempt && needs.route.outputs.runner || 'ubuntu-latest' }}
    # 在这里保留原有 steps。
```

已有 **8 个并行分片**时，给 `route` 加上 `with: { slots: 8 }`，保留原有矩阵，测试任务改用下面一行。

```yaml
runs-on: ${{ needs.route.result == 'success' && needs.route.outputs.attempt == github.run_attempt && fromJSON(needs.route.outputs.runners || '[]')[strategy.job-index] || 'ubuntu-latest' }}
```

- 一个路由只供一个任务或一组并行分片使用。多个路由要分别设置不同的 `key`（1–16 位小写字母或数字）。`slots` 填分片数（1–16），`wait-seconds` 可调整为 10–300 秒。
- **短窗口（10–14 秒）**。有预热池时，8 个分片可用 `with: { slots: 8, wait-seconds: 11 }`。从路由任务开始计时，11 秒内最多用 1.8 秒收集其他就绪设备。GitHub 排队和收尾另需时间。冷启动可能导致全部分片走托管。为兼容旧版 Coordinator，任务名仍显示最短 15 秒的预留期限。
- **已经在用智能兜底？** 同时替换上例中的 `uses` 和 `runs-on`。希望完整重跑时也优先使用本地设备，请移除根据 `github.run_attempt` 强制托管的 `hosted-only` 条件。保留其他主动选择托管的策略。升级应用不会改动已有工作流。
- 等待窗口为 15 秒或更长时，第一台本地 Runner 就绪后，路由最多再等 10 秒，总等待时间仍受 `wait-seconds` 限制。单个任务可立即分配，多个分片在本地名额够用时也会提前分配。每台就绪的 Runner 接一个分片，其余分片交给 GitHub 托管。确认首台 Runner 前，读取 GitHub 时遇到临时故障，路由最多重试两次。
- **完整重跑（Re-run all jobs）** 会重新申请设备和一次性标签。管理端会核实原发起人和重跑发起人均有仓库写权限。v0.20.0 及更早版本的管理端仍能接首轮任务，完整重跑时无法响应新的请求，等待超时后由 GitHub 托管。如果单独重跑分片时路由没有重跑，该分片直接使用 `ubuntu-latest`。
- **在测试进入 GitHub 队列之前**决定去向。迟到的虚拟机不会再启动一份测试。交接后设备掉线不在此兜底范围内。空闲 Runner 会过期，路由后应避免人工审批、并发排队或 `max-parallel` 限制。
- 恢复纯本地运行时，移除 `route` 和对应依赖，改回 `runs-on: sparemill`。仅关闭管理端开关会让仍在使用路由的工作流走 GitHub。

#### 通过仓库变量兜底

1. 给目标仓库的 GitHub App 或细粒度 PAT 授予 [Variables 读写权限](https://docs.github.com/en/rest/actions/variables)。新建 App 时可单独勾选。该权限也允许修改仓库的其他 Actions 变量。
2. 在「仓库」选择默认架构，或由兼容设备自动推荐。默认规格不超过 [GitHub 私库标准 Linux 配置](https://docs.github.com/en/actions/reference/runners/github-hosted-runners)的 2 vCPU 和 8 GB。开启「GitHub 托管兜底」，点「验证并保存」。管理端会在仓库中自动创建缺失的 Actions 变量 `SPAREMILL_HOSTED`，先将其设为 `local`，之后自动维护。同一仓库只用一个管理端写入该变量。
3. 工作流只需读取变量。从工作流预览复制建议行，保留原有分支和事件限制。以下示例仅适用于已限定可信事件的任务。

**无需手动创建变量。** 可到 GitHub 仓库的「Settings → Secrets and variables → Actions → Variables」查看。请勿在此填写令牌。若已有同名变量且值无法识别，管理端会提示冲突并保留原值。

如果原来用 `ubuntu-latest`，且已开启「自动选择架构」，可以用下面的简写。收到 `x64` 信号时，GitHub 继续使用 `ubuntu-latest`。本地仍可由 ARM64 或 x64 设备接单。

```yaml
runs-on: ${{ vars.SPAREMILL_HOSTED == 'x64' && 'ubuntu-latest' || 'sparemill' }}
```

如果仓库还需要 ARM64 托管选项，请用完整表达式。

```yaml
runs-on: ${{ vars.SPAREMILL_HOSTED == 'arm64' && 'ubuntu-24.04-arm' || vars.SPAREMILL_HOSTED == 'x64' && 'ubuntu-24.04' || 'sparemill' }}
```

管理端每 15 秒检查一次设备池，连续两次找不到架构、资源和功能都匹配的空闲设备时，切到对应架构的 GitHub 托管 Ubuntu。开启「自动选择架构」后，只有两种架构都没有合适的本地设备时，才切到托管 x64。容量恢复后，下次检查就切回本地。这个信号不会预留设备。GitHub [根据标签选择 Runner](https://docs.github.com/en/actions/how-tos/write-workflows/choose-where-workflows-run/choose-the-runner-for-a-job)，仅新运行会使用新的去向。已排队或运行中的任务不会改派。如需改派排队中的任务，请先核对去向，取消原运行后重新触发一次。

> [!WARNING]
> GitHub 托管分钟可能收费。撤销权限前请先关闭兜底并保存。管理端异常退出或断网时，GitHub 会保留上次同步的值。请先停用管理端，再到 GitHub「Settings → Secrets and variables → Actions → Variables」把 `SPAREMILL_HOSTED` 改为 `local`，也可以把工作流改回固定标签。恢复使用前核对上次同步去向。

### 缓存与任务分析

- **构建缓存**提供 npm、pnpm、pip、Go 和 Docker BuildKit 模板。在 checkout 中设置 `persist-credentials: false`，把模板贴在其后，替换原来对应的安装或构建步骤。按项目调整版本和路径，pnpm 项目需在 `package.json` 指定 `packageManager`。模板只在推送到默认分支时写入。[GitHub Actions 缓存](https://docs.github.com/en/actions/reference/workflows-and-actions/dependency-caching)可能对 PR 可读，勿放凭据、敏感依赖或私密文件。存储有额度限制，可能产生费用。
- **Docker** 按仓库开启。请先升级共享端。此后该仓库每台新 VM 都会准备无根 Docker 与 Buildx，启动会慢一些，建议从 2 vCPU、4 GiB 开始。在 `.dockerignore` 排除 `.git` 和密钥。[BuildKit 缓存](https://docs.docker.com/build/cache/backends/gha/)示例仅加载本地镜像，不推送。无需共享宿主机的 Docker 服务或缓存目录。
- **任务记录**按近 30 天内可核实的本地执行时长，逐个任务向上取整到分钟，再按 [GitHub 托管 Linux 标价](https://docs.github.com/en/billing/reference/actions-runner-pricing)估算等值，最多保留 1024 个任务。实际节省还受免费额度、运行速度差异、本机成本和云端用量影响。同工作流、任务名和架构有至少三次成功记录后，面板按历史中位数估算剩余时间，分别列出等待、准备 VM、执行用时中位数最长的任务。等待时间可能包含 VM 准备时间。重跑后通过的次数仅供排查。

CLI 提供 `cache --json` 与 `jobs --json`。在原有仓库和资源参数上，给 `configure` 添加 `--hosted-fallback=true` 或 `--docker=true`，给 `reserve` 添加 `--max-runners 2`。两个仓库开关各自独立，默认关闭。

### 对比本地与 GitHub Hosted（v0.25.0）

在 Coordinator 选中仓库，打开「仪表盘 → 成本与性能」。浏览器面板的「任务记录」和 CLI 的 `jobs --json` 中的 `dashboard` 也提供对比数据。

- **资源与任务。** 查看今日完成数、在线设备、已分配给 VM 的资源和当前可接单的余量。所有在线设备都上报上限时才显示总上限。本地占比统计同一工作流、同一组任务的全部已完成分片，单列 route，重跑时沿用的结果只算一次。
- **费用。** 可选「近 30 天」或「仅含 route 的运行」。用相同工作流名、任务名和分片号的标准 Ubuntu 托管成功记录，按每个任务向上取整到分钟后的费用中位数，估算本地成功任务替代的托管费用。再扣除一次实际观测到的 route 费用。含兜底和重跑的托管用量另列。免费额度、折扣、电费和硬件成本都会影响实际节省。
- **速度。** 查看各阶段的中位数、P95、样本量，以及按本地任务分布加权的比较。任务用时不含前面的 route，创建到开始可能与准备 VM 重叠。准备和删除耗时需要本地回执，缺数据时留空。
- **健康。** 可查看设备离线、磁盘空间不足、权限失效和删除回执缺失等提示。网络恢复后 Runner 自动复查。仅在空闲且持有主机锁、可核实归属时自动重试清理，最多三次。正在执行或状态不明的 VM 不动。授权被撤销后需要手动重连。

托管历史沿用已有的 Actions 读取权限，只为有已核实本地执行的工作流分批补齐。每个仓库最多保留 1,024 条已核实的本地任务和 4,096 条托管样本，最多扫描 1,000 次已结束的运行，每次最多 1,000 个任务。历史不完整时估算可能变化。托管样本不参与本地重试决策。

### Runner 中途掉线后自动重试

自动重试默认关闭。在 Mac 上打开「仓库」，切换到目标仓库，勾选「设备中途掉线时在其他设备重新运行一次」，再点「验证并保存」。浏览器面板的重试开关位于「GitHub 仓库设置」。令牌需要 **Administration 读写** 和 **Actions 读写**。只用于接单的只读 Actions 令牌需先更新。也可以在原有的 `configure` 命令后加 `--auto-retry-runner-loss=true` 开启，或用 `--auto-retry-runner-loss=false` 关闭。省略此参数会保留已保存的设置。

如果设备在 job 第一次运行时掉线，Coordinator 会核对设备上报和 GitHub 的任务结果。等 GitHub 确认原工作流已结束，且这个 job 的失败确实与失联有关时，Coordinator 会检查池中是否有架构和资源匹配的其他设备。有合适的设备可用后，任务会在全新 VM 中从第一步重跑一次。开启「自动选择架构」后，未指定架构的任务可以换到另一种架构重跑。自确认设备中断起，管理端最多等待 24 小时，让原工作流结束并等到备用设备。超过这个时间后，管理员仍可手动重跑。代码或测试失败、主动取消和原因不明的中断都保留原结果。在「任务记录」或 `jobs --json` 可查看重试决定。请将 `sparemill`、`sparemill-*` 和 `local-ci-*` 标签专供余力设备使用，GitHub 可以把任务交给任何标签相符的 runner。

开启前请确认工作流可以重复执行。例如，设备若在发布软件包后断电，重跑会再次执行发布步骤。GitHub 也会重跑依赖这个 job 的任务。[GitHub 单个 job 的重跑规则](https://docs.github.com/en/rest/actions/workflow-runs#re-run-a-job-from-a-workflow-run)

## 运行第一个任务

1. 在 Mac 上点「概览 → 检查工作流…」，在浏览器面板中点「检查验收工作流」。先确认你的私库默认分支是否已有[验收工作流](.github/workflows/smoke.yml)。缺少文件时打开预填的 GitHub 编辑器，核对路径和 YAML 后提交，受保护的分支可通过 PR 合并。若编辑器没有带入内容，可从面板复制或下载模板。已停用的工作流需要在 GitHub 启用，然后回面板点「重新检查」。
2. 员工开启共享后，点击 Mac 上的「运行验收」或浏览器面板中的「运行验收测试」。Coordinator 会选择可用设备的架构，派发一个真实的 GitHub 任务。也可以指定 ARM64 或 x64，在设备暂不可用时观察排队情况。在 Mac 上可直接从「概览」查看验收进度。
3. 核对验收结果。GitHub run 和 job 都成功，且实际执行设备已报告接单、创建和删除同一台 VM 时，面板才显示「全程通过」。可通过 GitHub 链接查看任务日志，或取消排队中的测试。失败和取消的任务会保留结果和链接。断线的设备恢复连接后可以补发删除回执。

默认分支上的普通 Linux job 只需写一行。

```yaml
runs-on: sparemill
```

### 选择哪些设备可以接单

在 Coordinator 的「仓库 → 任务默认设置 → 架构」选择「自动选择架构」，再点「验证并保存」。开启后，仓库设备池里满足条件的 ARM64 或 x64 设备都能跑 `sparemill`。只指定规格的任务（如 `sparemill-4cpu-8gib`）也适用。明确指定架构的任务只等该架构的设备。

请确认工具、Actions 和容器镜像兼容两种架构。缓存原生二进制文件时，建议在缓存键中加入 `${{ runner.arch }}`。已有仓库保留原设置。默认的推荐模式仍会选定并记住一种架构。

使用 CLI 时，在原有 `configure` 命令中加 `--default-arch auto`、`--default-arch arm64` 或 `--default-arch x64`，再用 `status --json` 核对 `default_arch`。自动选择架构需要 Coordinator v0.17.0 或更高版本。

| 任务要求 | `runs-on` |
| --- | --- |
| 使用仓库默认配置 | `sparemill` |
| 工具必须在 Intel/AMD 或 ARM64 上运行 | `sparemill-x64` 或 `sparemill-arm64` |
| 沿用仓库架构设置，4 vCPU 和 8 GiB 内存 | `sparemill-4cpu-8gib` |
| ARM64，4 vCPU 和 8 GiB 内存 | `sparemill-arm64-4cpu-8gib` |

省略规格时，VM 默认使用仓库设置中的 CPU 和内存。一台设备扣除员工预留后，必须同时满足任务的 CPU 和内存要求，资源不足时任务继续排队。已有的 `local-ci-arm64` 和 `local-ci-x64` 仍分别对应原设备池。默认仅同仓默认分支上的 `push` 和 `workflow_dispatch` 可以请求新 VM。

### 智能调度

在 Coordinator v0.23.0 及以上版本 中打开「仓库 → 任务默认设置 → 智能调度」，再点「验证并保存」。此功能按仓库开启，默认关闭。继续使用 `runs-on: sparemill` 或已有的[智能兜底](#智能兜底)配置即可。单独开启智能调度不会启用 GitHub 托管。

还没接入仓库时，可先打开「仓库 → 第一个仓库 → 智能调度」，或运行 `"$coord" configure --smart-scheduling=true`。即使首次同时勾选多个仓库，此设置也只对第一个仓库生效。

Runner 上报当前能提供的 CPU 和内存，已计入[智能共享](#智能共享)对额度的调整。Coordinator 根据待跑任务数、设备余量和并发名额安排新 VM，每台 VM 另计 512 MiB 虚拟化开销。可选设备少的任务优先。任务少时可以给单个任务更多资源，排队时则优先让更多任务接单。运行中的 VM 保持原规格。

- CPU 和内存下限默认跟随仓库设置。如果任务能用更少的 CPU 运行，可调低「每台虚拟机最低 vCPU 数」。内存不会低于仓库设置。明确指定规格的标签（如 `sparemill-4cpu-8gib`）始终按指定规格执行。
- 自动增配最多到默认 vCPU 的 3 倍且不超过 8 vCPU。增配时内存可随 CPU 提升到每核 2 GiB，最多 12 GiB。仓库默认配置更高时保留原值。串行任务多分 CPU 也可能没有明显提速。
- 模拟两台各可分享 6 核、32 GiB、并发上限为 4 的设备。只有两个任务时，每个可分到 6 核、12 GiB。八个任务同时到达时，最低 2 核能接 6 个，允许最低 1 核可按每台 2、2、1、1 核接满 8 个。实际有多少任务需要托管兜底，还取决于 VM 能否在路由窗口关闭前就绪。

使用 CLI 时给 `configure` 加上 `--smart-scheduling=true`。仅当仓库中所有未指定规格的任务都支持单核运行时，才建议加 `--scheduling-min-cpus 1`。设为 `0` 可恢复跟随仓库默认值。运行 `go test -v ./internal/coordinator -run TestSmartSchedulingSimulation` 可复现双机模拟。

### 可信分支和 PR

如果你信任私库中所有具备写权限的人在代码评审前运行任务，可在 Coordinator 的仓库设置中打开「允许本仓库的可信分支和 PR」。每个仓库独立设置，默认关闭。使用 CLI 时，在原有 `configure` 命令中添加 `--trusted-branches=true`，保留仓库和 VM 规格，再用 `status --json` 核对 `trusted_branches`。设为 `false` 可恢复默认策略。

- `pull_request` 必须来自已连接的同一仓库，目标为默认分支。源仓库、分支和提交必须与本次运行一致。Fork 和 `pull_request_target` 不能申请新 VM。
- 对其他分支的推送和手动运行，Coordinator 会核对当前分支的最新提交，需要 Contents 读取权限。旧提交和已删除的分支不会启动 VM。
- 以上两类任务都会核验原始发起人是否为具有[仓库写权限](https://docs.github.com/en/rest/collaborators/collaborators#get-repository-permissions-for-a-user)的个人账号。信息不全或不匹配时不创建 VM，原因显示在队列中。

请同时配置工作流条件，将外部 PR、机器人任务和不支持的事件留在托管环境，提交前核对建议行。当 Coordinator 发现同一设备池还有未通过策略检查的排队任务时，会暂停为这个池注册新的 Runner。注册完成后由 GitHub 选择标签匹配的任务，仅靠接单筛选无法隔离不可信工作流。设备离线时，已排队的任务不会自动改派到 GitHub 托管环境。

来宾是带 Git 和 curl 的精简 Ubuntu 环境，任务以无 sudo 的 `ci` 用户运行。构建镜像可在仓库设置里打开无根 Docker。需要 sudo、特权容器、Xcode 或完整 GitHub 托管镜像工具集的任务请使用相应环境。

<a id="在-coordinator-看队列跑首次验收"></a>

<details>
<summary>排队诊断和任务记录</summary>

**看排队原因。** 配置仓库后打开 Coordinator。面板自动读取 GitHub 的排队任务，每项显示工作流、job 名称、链接、请求标签、创建时间和影响本池接单的条件。例如 x64 的构建需要 4096 MiB，而唯一开启共享的 x64 设备当前只能提供 2048 MiB，面板会列出这个差额。采样时间和设备最后上报时间同时可见。设备超过 45 秒未上报即标为状态未知。Coordinator 大约每 45 秒从 GitHub 采样一次。来源分支和触发事件决定哪些任务能让本池新建 VM。已有设备在准备匹配的 Runner 时，具体分给哪个 job 仍由 GitHub 确认。

打开 **任务记录** 可以查看本池实际执行的普通 job，并导出 CSV。每条记录用 GitHub 的 runner 身份核对设备，列出 job 链接、架构、结果、创建至开始时长、VM 准备时长、执行时长和 VM 删除回执。创建至开始可能包含依赖或审批等待，VM 准备是接单至准备启动 runner 的间隔。时间戳缺失的字段留空，尚未收到删除回执时显示「待回执」。每个仓库最多保留 1024 个已核对的 job。队列采样漏掉的旧工作流重跑可能缺少记录，界面会显示尚未匹配的设备租约数。

管理端按仓库保存最近一次验收，整个管理端共保存最近 1024 条租约观测。状态界面只监听本机管理端口。

</details>

## 没有公网地址时怎样连接

```mermaid
flowchart LR
    subgraph device["员工电脑"]
        runner["Runner"] -->|创建并回收| vm["单任务 Ubuntu 虚拟机"]
    end
    runner -->|通过公司内网或 VPN 接单| coord["Coordinator"]
    coord -->|查看排队任务| gh["GitHub Actions"]
    vm -->|领取一个任务| gh
```

<details>
<summary>网络与调度细节</summary>

员工设备无需配置公网入口，coordinator 也无需接收 GitHub webhook。Tailscale 优先尝试直连，网络条件受限时可经过中继。VM 从普通出站链路访问 GitHub 和软件源，tailnet 凭据只留在宿主机。已有企业 VPN 的团队也能将同一个设备 API 放在内网 HTTPS 反向代理之后。设备端要求远程地址使用 HTTPS，同机测试可用 `http://127.0.0.1:8787`。[Tailscale 连接方式](https://tailscale.com/docs/reference/connection-types)

Coordinator 轮询 GitHub 的 queued / in_progress workflow runs 及其中的排队 job，按任务标签扣除已有租约。自动选择架构时，ARM64 和 x64 设备共用同一份待领取任务计数。设备领取租约后，coordinator 签发一次性 JIT 配置。GitHub 决定把哪个符合标签的 job 交给上线的 runner。每台 VM 独立保存租约、恢复记录和删除回执，便于崩溃后逐台核对和清理。首次构建模板或需要从头安装工具时，启动会较慢。若池内没有可用设备，job 会留在 GitHub 队列。用相同标签重跑仍会进入同一队列。要改用 GitHub 托管机器，请取消等待中的运行，再派发已配置托管 runner 标签的工作流。如果工作流提供执行环境选项，也可以在派发时选择托管标签。[GitHub 路由及 ephemeral runner](https://docs.github.com/en/actions/reference/runners/self-hosted-runners)

</details>

## 试点边界

- **只接可信私库。** 仓库成员、能够触发构建的人、第三方 Actions、依赖与员工宿主机都属于信任边界。分支和事件筛选控制何时增减容量，不能约束 GitHub 最终按标签分派的内容。请限制可编辑和触发工作流的人员，将外部 PR、发布签名、生产部署和高敏感数据留在专用环境。
- **验证公司网络隔离。** 程序不给 VM 挂载宿主目录，来宾用户受限，并对该用户到常见私网地址的出站流量设限。企业网段、全局可路由 IPv6、DNS、代理及宿主 NAT 均应由 IT 在试点网段验证，并按公司策略使用宿主防火墙或网络分段。
- **设备掉线时。** 任务还在 GitHub 队列里时，该仓库设备池中另一台开启共享、架构匹配且资源足够的设备可以接手。任务开始后失去设备时，管理端按上面的失联自动重试设置处理。也可以到 GitHub Actions 手动重跑已失败的 job。员工主动暂停共享会让当前任务正常完成。电脑断电时磁盘可能暂时保留，需待同一员工用户重启程序后再核验并清理。GitHub 作业日志在 Actions 中查看，当前版本没有集中归档 guest 诊断日志。
- **在计费基线上算钱。** 用真实减少的云账单扣除电耗、重跑、维护及回退费用，同时观察前台应用延迟与员工继续参与的意愿。任务记录里的托管等值可用作参考，实际支出请核对账单。[试点指标及竞品对照](docs/plan.zh-CN.md)

## 让本机 AI 助手操作

打开与程序同一个操作系统账号下的 agent，复制一段符合你意愿的提示词即可。管理员可说「列出正在等的 job、链接和原因」。员工可说「帮我接入公司的 Runner，给我保留 4 个逻辑 CPU 和 8 GiB 内存，配对后保持暂停」。已安装 Skill 的 agent 也可以通过 `$sparemill-admin` 或 `$sparemill-runner` 指定角色。GitHub 令牌和一次性配对码由本人在本机面板输入，聊天中只填写仓库、设备地址、名称和资源额度。[完整提示词](internal/guides/prompts.md)

<details>
<summary>CLI 路径、Skill 和常用命令</summary>

### 找到 CLI 与 Skill

CLI 就在对应角色的发布包内。下列示例用两个 shell 变量表示路径，只需设置本机安装的那个角色。macOS 假设已将应用拖入「应用程序」，若放在别处请替换路径。

```sh
coord="/Applications/SpareMill Coordinator.app/Contents/MacOS/sparemill-coordinator"
runner="/Applications/SpareMill Runner.app/Contents/MacOS/sparemill-runner"
```

Linux 在解压两个发布包的父目录中设置路径。下面使用 x64 包，ARM64 主机将路径中的 `x64` 改为 `arm64`。

```sh
coord="./sparemill-coordinator-linux-x64/sparemill-coordinator"
runner="./sparemill-runner-linux-x64/sparemill-runner"
```

每个程序都包含中英文提示词及自己角色的 Skill。以下命令按该应用保存的界面语言显示或安装 Skill。例如，管理员执行以下命令。员工安装时将 `"$coord"` 换成 `"$runner"`。重复安装会保留已修改的文件并提示冲突。

```sh
"$coord" skills prompts
"$coord" skills show
"$coord" skills install --dir "$HOME/.agents/skills"
```

### 管理员与员工的常用命令

面板与 CLI 使用同一账号、同一数据目录下的程序实例。业务命令会在需要时启动本机后台程序。新安装时，查询状态或通过 CLI 首次配对都不会开启设备共享。将 `--json` 加在业务命令后，可让脚本或 agent 读取结构化结果。

| 要做什么 | 在相应角色的机器上执行 |
| --- | --- |
| 验证 GitHub 连接 | `"$coord" github verify --id GITHUB_ID --json` |
| 查看已授权的可添加仓库 | `"$coord" connection available --id GITHUB_ID --json` |
| 批量添加仓库，暂不分配设备 | `"$coord" connection add --from GITHUB_ID --repo acme/web --repo acme/api --pool none` |
| 创建包含两台已配对设备的池 | `"$coord" pool create --name Design --device DEVICE_ID --device SECOND_ID` |
| 为指定仓库分配设备池 | `"$coord" pool assign --repo acme/web --pool POOL_ID` |
| 切换队列、任务记录和验收所用的仓库 | `"$coord" connection switch --id acme/web` |
| 暂停或恢复一个团队 | `"$runner" connection pause --id TEAM_ID` · `"$runner" connection resume --id TEAM_ID` |
| 查看配置、排队原因和设备 | `"$coord" status --json` · `"$coord" queue --json` · `"$coord" devices --json` |
| 查看执行记录或导出 CSV | `"$coord" jobs --json` · `"$coord" jobs --csv > sparemill-jobs.csv` |
| 在管理员的私密终端生成配对码 | `"$coord" invite` |
| 撤销指定设备 | `"$coord" revoke --id DEVICE_ID` |
| 派发一次真实验收并等待最多 15 分钟 | `"$coord" smoke run --arch auto --wait --timeout 15m --json` |
| 查看最近一次验收及其删除回执 | `"$coord" smoke status --json` |
| 查看本机状态、设置留给自己的资源 | `"$runner" status --json` · `"$runner" reserve --cpu 4 --memory 8GiB` |
| 更新本机预留，并启用仅接电时接新任务 | `"$runner" reserve --cpu 4 --memory 8GiB --only-on-ac=true` |
| 生成可交给 IT 的诊断 | `"$runner" diagnostics --json` |
| 员工选择开始共享 | `"$runner" start` |
| 生成五份独立邀请 / 查看领取状态 | `"$coord" invite --count 5` · `"$coord" invites --json` |
| 工作日夜间、空闲 15 分钟后接单 | `"$runner" reserve --cpu 4 --memory 8GiB --idle-only=true --schedule weekdays@18:00-08:00` |
| 暂停一小时或到明早九点 | `"$runner" pause --for 1h` 或 `"$runner" pause --until tomorrow` |
| 员工选择暂停接新任务，等当前任务完成 | `"$runner" pause`，随后查看 `"$runner" status --json`，直到状态为 `paused` |

**GitHub 连接和 Runner 池。** 运行 `status --json` 查看 `github_connections[].id`、`connections[].github_id`、`connections[].pool_id` 和 `pools[].id`，用 `devices --json` 查看设备 ID。用 `github pause|resume|verify|reauthorize|disconnect --id GITHUB_ID` 管理整条 GitHub 连接。`github connect --personal` 或 `github connect --org acme` 返回临时设置链接，原有 `github connect --repo acme/web` 仍可用，请在管理端本机私下打开并在 GitHub 确认授权。用 `pool update --id POOL_ID --name Design --device DEVICE_ID` 替换成员时，每台需保留的设备都要写一次 `--device`。清空成员使用 `--empty`，删除未分配的设备池用 `pool delete --id POOL_ID`。

**仓库与团队 ID。** 运行对应程序的 `status --json`，读取 `connections[].id`。管理端使用 `owner/repo`，共享端使用本地团队 ID。两个程序都支持 `connection pause`、`connection resume`、`connection switch` 和 `connection disconnect`，在命令后加 `--id ID` 指定目标。`draining=true` 表示清理完成后才会移除连接。执行 `smoke run` 前请核对当前仓库。

`state=accepting` 表示员工已开启共享。此时 `activity` 会显示 `connecting`（正在连接）、`waiting_for_capacity`（等 CPU 或内存）、`waiting_for_power`（等外接电源）、`waiting_for_disk`（等磁盘）、`waiting_for_idle`（等设备空闲）、`waiting_for_schedule`（等共享时段）、`waiting_for_connection`（全部团队已暂停）或 `waiting_for_job`（轮询任务）。只有 `capacity_known` 为真时，`shareable_cpu` 和 `shareable_memory_mib` 才代表本次测出的余量。例如保留全部 CPU 的电脑可以开启共享，但需要有 CPU 可用才会请求任务。要判断某个排队 job 能否使用这台设备，管理员可用 `devices` 核对设备最近上报的时间、架构和余量，再与 `queue` 中该 job 的标签、等待原因和仓库 VM 规格对照。最终分配由 GitHub 确认。

通过 CLI 输入新 PAT 或设备配对码时，用 `--token-stdin` 或 `--code-stdin` 从标准输入读取凭据。在 macOS 上，可以把钥匙串的输出直接送给程序。请用钥匙串中已有的项目名称替换示例名称，并将仓库、地址和设备名换成自己的值。Linux 上可以把管道左侧换成公司的本地密码管理器命令。没有配置密码管理器时，直接在本机面板输入。生成配对码的 `invite` 会输出可用凭据，在会记录输出的 agent 会话中请由管理员在面板生成并私下交付。

```sh
security find-generic-password -s 'SpareMill GitHub token' -w |
  "$coord" configure --repo acme/build --cpu 2 --memory 3GiB --token-stdin
security find-generic-password -s 'SpareMill pairing code' -w |
  "$runner" pair --url https://ci.example.ts.net --name "Design Mac" --code-stdin
```

**添加连接。** 共享端加入其他团队时，在上面的 `pair` 命令后加 `--add`。未加这个参数时，`pair` 可能替换主连接。管理端使用 PAT 添加其他私库时，将该仓库的令牌通过管道传给 `"$coord" connection add --repo acme/api --token-stdin`。

本机程序会在 CLI 命令返回后继续运行。要退出，可执行 `"$coord" service stop` 或 `"$runner" service stop`。员工想让已有任务正常结束时，先暂停接单并等到 `paused` 再退出。验收等待超时后，可用返回的 `check_id` 继续跟踪原测试，例如 `"$coord" smoke status --check-id CHECK_ID --wait --timeout 15m --json`。

</details>

## 从源码构建

需要 Go 1.23 或更高版本。Mac 上请安装 Xcode Command Line Tools 并启用 cgo（`CGO_ENABLED=1`）构建管理端，以支持钥匙串。构建时会下载已锁定版本的 YAML 解析库。[第三方许可](docs/third-party-notices.txt)

```sh
go test -race ./...
go vet ./...
mkdir -p dist
go build -o dist/sparemill-coordinator ./cmd/coordinator
go build -o dist/sparemill-runner ./cmd/runner
```

在 Mac 上运行 [`scripts/macos/test-native.sh`](scripts/macos/test-native.sh) 可验证邀请解析、设置冲突、仓库切换和重启判断。测试使用样例数据，不会替换已安装的应用。

运行 `./dist/sparemill-coordinator` 并[连接仓库](#管理员只需设置一次)。可按「运行第一个任务」验证自己的设备。下载包和更新内容见 [v0.25.0 发布说明](https://github.com/rx1223/sparemill/releases/tag/v0.25.0)。

两个程序都支持 `--version`、`--no-browser` 和 `--data-dir`。使用 `--no-browser` 可只启动服务，不打开面板。无桌面的 Coordinator 可以通过 SSH 转发本地管理端口 8786，再在管理员浏览器里打开程序输出的本机会话入口。请妥善保管该地址。用户状态默认位于 macOS 的 `~/Library/Application Support/Local CI/` 或 Linux 的 `$XDG_CONFIG_HOME/Local CI/`（默认 `~/.config/Local CI/`）。配置使用仅当前账户可读写的文件，设备端只保存自己的凭据。管理员的 GitHub token 保存在 Coordinator 端。生产试点应使用公司管理的账户和加密磁盘。

在 macOS 上安装含 Swift 编译器和 AppKit SDK 的 Xcode Command Line Tools，再运行 `./scripts/package.sh` 生成所有发布包和 SHA-256 清单，产物在 `dist/`。构建员工安装包时脚本会下载固定版本的 Canonical 官方原包并核验。已有原包时可设置 `SPAREMILL_MULTIPASS_PKG` 为其绝对路径，复用本地文件。安装向导包含随 Multipass 分发的完整许可。[Canonical 官方发布](https://github.com/canonical/multipass/releases/tag/v1.17.2) · [该版本的 macOS 第三方许可](https://github.com/canonical/multipass/blob/v1.17.2/packaging/macos/LICENCE.html)

Mac 更新使用 Sparkle 2.10.1。发布者以 `SPAREMILL_SIGN_UPDATES=1` 运行打包脚本，将生成的两份 appcast XML 和最终的两个通用 ZIP 一起上传。更新清单和 ZIP 均使用钥匙串内 `sparemill-release-v1` 账户的 Ed25519 密钥签名，后续发布需保留这把密钥。单独分发的构建可以用 `SPAREMILL_UPDATE_PUBLIC_KEY` 和 `SPAREMILL_UPDATE_ACCOUNT` 指定自己的公钥及匹配账户。[Sparkle 发布指南](https://sparkle-project.org/documentation/publishing/)

[Pages 发布流程](.github/workflows/update-pages.yml)先用公钥验证两份签名清单和两个通用 ZIP，再发布[共享端](https://rx1223.github.io/sparemill/updates/runner.json)和[管理端](https://rx1223.github.io/sparemill/updates/coordinator.json)的静态清单。每份清单均包含签名 XML 原文和 SHA-256 校验值。验证失败时保留上一份部署。需要手动刷新时，在 GitHub「Actions → Publish signed Mac updates → Run workflow」选择 `main`，流程会读取最新正式版。签名私钥留在发布用的 Mac 上。

正式分发员工安装包时，在构建机设置 `SPAREMILL_APPLICATION_IDENTITY`（Developer ID Application 证书）、`SPAREMILL_INSTALLER_IDENTITY`（Developer ID Installer 证书）和 `SPAREMILL_NOTARY_PROFILE`（已配置的 notarytool 钥匙串凭据名称），再运行同一构建脚本。脚本签名 Runner 及其安装包，并在 Apple 接受公证、附加并验证公证票据、通过 Gatekeeper 检查后生成最终校验清单。

已有的打包流程仍可使用对应的 `LOCAL_CI_*` 环境变量。

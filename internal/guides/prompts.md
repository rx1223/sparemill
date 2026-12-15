# 可复制给本机 agent 的余力提示词

**简体中文** · [English](https://github.com/rx1223/sparemill/blob/main/internal/guides/prompts.en.md)

用运行相应程序的本机账号打开 agent。将下面一段发给它，先替换引号内的占位内容。已安装对应 skill 时，可在开头加上 `$sparemill-admin` 或 `$sparemill-runner`。

完整指引见[管理员 Skill](https://github.com/rx1223/sparemill/blob/main/internal/guides/sparemill-admin/SKILL.md) 或[员工 Skill](https://github.com/rx1223/sparemill/blob/main/internal/guides/sparemill-runner/SKILL.md)。

## 管理员首次接入

> 请用本机发布包里的 sparemill-coordinator 把这台 Coordinator 接到可信私库「填写 owner/repo」，每个测试 VM 用 2 vCPU 和 3 GiB。先用 --help 和 status --json 核对用法及配置。令牌由我在本机安全输入。确认仓库与规格后，检查设备接入地址和配对方式。如果需要一次性配对码，由我在本机面板生成并交付员工。请保密所有凭据，只回报操作结果。

## 连接已有 App

> 请检查本机管理端版本及 GitHub 连接，帮我导入「填写 App ID 或 Client ID」在「填写账号或组织」下的安装实例。我会在本机选择 PEM 文件。请勿将私钥放入聊天或日志。连接前核对应用和所有者，若已连接该实例，只报告状态并保持原样。最后验证连接及私钥保存位置，保留原有私钥、仓库、设备和 Runner 池。

## 连接 App 并指定接单设备

> 请用本机 sparemill-coordinator CLI 核对版本、GitHub 连接、仓库、设备池和已配对设备 ID。请帮我在本机面板为「填写 owner/repo」新增一个 GitHub App，我会在 GitHub 确认授权。仅通过这个 App 连接「填写 owner/repo」，新建名为「填写池名称」的池，只允许「填写设备 ID」接收这个仓库的新任务。保留其他连接、设备池成员、配对和虚拟机设置。如果仓库已连接，请先报告现有范围并停止操作。凭据和设置链接请保密，最后核对仓库、应用和设备名单。

## 管理员诊断与验收

> 请用本机 sparemill-coordinator 查看队列，列出等待的 job 链接和原因。先检查 GitHub 连接是否暂停。按获准接单的设备最近上报的状态、架构和余量核对各 job 的要求，缺少观测时请说明。若已有验收，请跟到结果。需要新验收且有合适设备时，请用 smoke run 派发一次。分别告诉我 GitHub 的结果与执行设备的 VM 删除回执。

## 员工首次接入

> 请用本机发布包里的 sparemill-runner 连接 IT 给的地址「填写 HTTPS 地址」，设备名用「填写设备名」。先用 --help 和 status --json 看用法及当前状态。配对码由我在本机安全输入。请给我保留 4 个逻辑 CPU 和 8 GiB 内存。完成后检查实际设置并保持暂停。

## 员工开启或暂停

> 请用本机 sparemill-runner 开始共享这台已配对的电脑，沿用现有预留。告诉我是否已开启、目前能拿出几个 CPU 和多少内存。如果还在连接、等资源或等任务，请报告实际状态。只有看到 GitHub 分配结果时才告诉我具体接到了哪个 job。

> 请用本机 sparemill-runner 暂停这台电脑接新任务，让当前任务跑完。等状态变成已暂停后告诉我。

import AppKit
import Darwin
import SwiftUI
import UniformTypeIdentifiers

private typealias Record = [String: Any]

private extension Dictionary where Key == String, Value == Any {
    func value(_ key: String) -> String {
        if let string = self[key] as? String { return string }
        if let number = self[key] as? NSNumber { return number.stringValue }
        return ""
    }
    func flag(_ key: String) -> Bool { self[key] as? Bool ?? false }
    func rows(_ key: String) -> [Record] { self[key] as? [Record] ?? [] }
}

private func jobArchitecture(_ value: String, _ model: NativePanelModel) -> String {
    switch value {
    case "auto": return model.t("Auto (ARM64 or x64)", "自动（ARM64 或 x64）")
    case "arm64": return "ARM64"
    default: return value
    }
}

private func deviceCapacity(_ record: Record, _ model: NativePanelModel) -> String {
    guard let sharing = record["sharing"] as? Record,
          let maximumCPU = sharing["max_cpus"] as? Int,
          let maximumMemory = sharing["max_memory_mib"] as? Int else {
        return record.flag("capacity_known") ? guestSize(record) : ""
    }
    let limit = capacityText(maximumCPU, maximumMemory)
    let available = capacityText(sharing["cpus"] as? Int ?? 0, sharing["memory_mib"] as? Int ?? 0)
    return model.t("Available \(available)   ·   Smart Sharing limit \(limit)",
                   "当前可用 \(available)   ·   智能共享上限 \(limit)")
}

private func guestSize(_ record: Record, prefix: String = "") -> String {
    guard let cpu = record["cpus"] as? Int, cpu > 0,
          let mib = record["memory_mib"] as? Int, mib > 0 else { return "—" }
    return prefix + capacityText(cpu, mib)
}

private func capacityText(_ cpu: Int, _ mib: Int) -> String {
    mib % 1024 == 0 ? "\(cpu) vCPU · \(mib / 1024) GiB" : "\(cpu) vCPU · \(mib) MiB"
}

private struct RepositoryScheduling {
    var enabled: Bool
    var minimumCPUs: Int

    init(_ record: Record = [:]) {
        enabled = record.flag("smart_scheduling")
        minimumCPUs = record["scheduling_min_cpus"] as? Int ?? 0
    }

    func write(to fields: inout [String: String]) {
        fields["smart_scheduling"] = String(enabled)
        fields["scheduling_min_cpus"] = String(minimumCPUs)
    }

    func valid(for cpus: Int) -> Bool {
        minimumCPUs >= 0 && minimumCPUs <= cpus
    }

    func minimumSize(_ record: Record) -> String {
        guard enabled, minimumCPUs > 0, let memory = record["memory_mib"] as? Int else { return guestSize(record) }
        return capacityText(minimumCPUs, memory)
    }
}

private func localDate(_ text: String) -> String {
    guard !text.isEmpty else { return "—" }
    let formatter = ISO8601DateFormatter()
    formatter.formatOptions.insert(.withFractionalSeconds)
    let date = formatter.date(from: text) ?? ISO8601DateFormatter().date(from: text)
    return date?.formatted(date: .abbreviated, time: .shortened) ?? text
}

private func githubURL(_ text: String) -> URL? {
    guard let url = URL(string: text), url.scheme == "https", let host = url.host,
          ["github.com", "docs.github.com"].contains(host.lowercased()),
          url.user == nil, url.password == nil else { return nil }
    return url
}

private struct GitHubLink: View {
    let title: String
    let destination: String
    var body: some View {
        if let url = githubURL(destination) { Link(title, destination: url) }
    }
}

private func copyText(_ value: String) {
    NSPasteboard.general.clearContents()
    NSPasteboard.general.setString(value, forType: .string)
}

private func saveText(_ value: String, named filename: String, type: UTType) {
    let dialog = NSSavePanel()
    dialog.nameFieldStringValue = filename
    dialog.allowedContentTypes = [type]
    dialog.canCreateDirectories = true
    dialog.begin { response in
        guard response == .OK, let url = dialog.url else { return }
        do { try value.write(to: url, atomically: true, encoding: .utf8) }
        catch { NSApp.presentError(error) }
    }
}

private struct DataRow: Identifiable {
    let id: String
    let record: Record
    static func make(_ entries: [Record], key: String = "id") -> [DataRow] {
        entries.enumerated().map { index, entry in
            let identifier = entry.value(key)
            return DataRow(id: identifier.isEmpty ? String(index) : identifier, record: entry)
        }
    }
}

private struct EmptyLine: View {
    let icon: String
    let text: String
    var body: some View {
        Label(text, systemImage: icon).foregroundStyle(.secondary)
    }
}

private func stateName(_ key: String, _ model: NativePanelModel) -> String {
    let names: [String: (String, String)] = [
        "available": ("Available", "可接单"), "paused": ("Paused", "已暂停"),
        "busy": ("Working", "执行中"), "draining": ("Finishing current job", "正在完成任务"),
        "recovering": ("Cleaning up", "正在回收"), "unknown": ("No recent report", "尚无近期报告"),
        "error": ("Needs attention", "需要检查"), "waiting_for_power": ("Waiting for AC power", "等待外接电源"),
        "waiting_for_idle": ("Waiting for idle time", "等待电脑空闲"), "waiting_for_schedule": ("Outside sharing hours", "不在共享时段"),
        "pending_arch": ("Waiting for an architecture", "等待确定架构"),
        "different_arch": ("Different architecture", "架构不匹配"),
        "docker_required": ("Update Runner for Docker", "请更新 Runner 以支持 Docker"),
        "insufficient_resources": ("Not enough CPU or memory", "CPU 或内存不足"),
        "waiting_for_disk": ("Waiting for disk space", "等待磁盘空间"),
        "waiting_for_load": ("Waiting for device load to recover", "等待设备负载恢复"),
        "pending": ("Pending", "待加入"), "used": ("Used", "已使用"), "revoked": ("Revoked", "已撤销"),
        "expired": ("Expired", "已过期"), "queued": ("Queued", "排队中"), "in_progress": ("Running", "运行中"),
        "completed": ("Completed", "已完成"), "success": ("Succeeded", "成功"), "failure": ("Failed", "失败"),
        "cancelled": ("Cancelled", "已取消"), "skipped": ("Skipped", "已跳过"),
        "timed_out": ("Timed out", "超时"), "ready": ("Ready", "已就绪"), "missing": ("Missing", "未找到"),
        "disabled": ("Disabled", "已停用"), "different": ("Check workflow contents", "请检查工作流内容")
    ]
    if let name = names[key] { return model.t(name.0, name.1) }
    return key.isEmpty ? "—" : key
}

struct NativeCoordinatorView: View {
    @ObservedObject var model: NativePanelModel
    let section: NativeSection

    var body: some View {
        if section == .devices {
            CoordinatorDevices(model: model)
        } else if section == .github {
            CoordinatorGitHub(model: model)
        } else if section == .pools {
            CoordinatorPools(model: model)
        } else {
            VStack(spacing: 0) {
                if section == .repository {
                    CoordinatorRepository(model: model)
                } else {
                    if model.connections.count > 1 || model.connections.contains(where: { $0.unavailable }) {
                        RepositorySwitcher(model: model)
                        Divider()
                    }
                    if section == .jobs { CoordinatorJobs(model: model) }
                    else { CoordinatorOverview(model: model) }
                }
            }
            // Close old workflow sheets and discard unsaved PATs when the active
            // repository changes, including changes made outside this window.
            .id(model.status.value("connection_id"))
        }
    }
}

private struct RepositorySwitcher: View {
    @ObservedObject var model: NativePanelModel
    var body: some View {
        HStack {
            let selected = model.connections.first(where: { $0.selected })
            Menu {
                ForEach(model.connections) { item in
                    Button { model.connectionAction("switch", item) } label: {
                        let suffix = item.unavailable ? model.t(" (paused)", "（已暂停）") : ""
                        Label(item.name + suffix, systemImage: item.selected ? "checkmark" : "folder")
                    }.disabled(item.selected || item.draining)
                }
            } label: {
                Label(model.status.value("repository"), systemImage: "folder")
            }
            .fixedSize(horizontal: false, vertical: true)
            .disabled(model.busy || model.connections.count < 2)
            .accessibilityLabel(model.t("Switch repository", "切换仓库"))
            if selected?.draining == true { Text(model.t("Disconnecting", "正在断开")).foregroundStyle(.secondary) }
            else if selected?.unavailable == true { Text(model.t("Paused", "已暂停")).foregroundStyle(.secondary) }
            Spacer()
            Button(model.t("Manage…", "管理…")) { model.navigate(.repository) }
        }.padding(.horizontal).padding(.vertical, 10)
    }
}

private struct CoordinatorOverview: View {
    @ObservedObject var model: NativePanelModel
    @State private var testArch = "auto"
    @State private var showingSmokeSetup = false
    @State private var workflowShortcut: DataRow?
    private var queue: Record { model.datasets["queue"] ?? [:] }
    private var smoke: Record { model.datasets["smoke"] ?? [:] }
    private var configured: Bool { model.status.flag("configured") }
    private var current: NativeConnection? { model.connections.first { $0.selected } }
    private var paused: Bool { current?.unavailable == true }
    private var readiness: Record { model.datasets["readiness"] ?? [:] }
    private var hasMembers: Bool { (readiness["members"] as? Int ?? 0) > 0 }

    @ViewBuilder private func capacity(_ current: NativeConnection) -> some View {
        if current.poolID == "none" {
            Label(model.t("No devices assigned. Choose a pool to start receiving jobs.",
                          "尚未分配设备。请为仓库选择设备池才能接单。"), systemImage: "person.2")
            Button(model.t("Assign Runner Pool…", "分配 Runner 池…")) { model.navigate(.pools) }
        } else if model.devices.isEmpty {
            Button(model.t("Invite your first device…", "邀请第一台设备…")) { model.navigate(.devices) }
                .buttonStyle(.borderedProminent)
        } else if !hasMembers {
            Button(model.t("Add devices to this pool…", "向此设备池添加成员…")) { model.navigate(.pools) }
        } else {
            let ready = readiness.value("ready")
            LabeledContent(model.status.flag("smart_scheduling") ? model.t("Ready at minimum size", "满足最低规格的设备") : model.t("Ready for job defaults", "满足默认任务规格的设备")) {
                Button(ready + " / " + readiness.value("members") + model.t(" devices", " 台设备")) {
                    model.navigate(.devices)
                }
            }
            if ready == "0" {
                let reasons = (readiness["blockers"] as? [String:String]) ?? [:]
                let names = Set(reasons.values).sorted().map { stateName($0, model) }
                Label(names.joined(separator: " · "), systemImage: "hourglass")
                    .foregroundStyle(.secondary).font(.callout)
            }
            Button(model.t("Review repository workflows…", "查看仓库工作流…")) {
                model.errorMessage = ""
                workflowShortcut = DataRow(id: "", record: [:])
            }.disabled(model.busy)
        }
    }

    var body: some View {
        Form {
            Section(model.t("Repository", "仓库")) {
                if configured {
                    LabeledContent(model.t("Connected repository", "已连接仓库")) {
                        GitHubLink(title: model.status.value("repository"), destination: "https://github.com/" + model.status.value("repository"))
                    }
                    let scheduling = RepositoryScheduling(model.status)
                    let arch = jobArchitecture(model.status.value("default_arch"), model)
                    if scheduling.enabled {
                        LabeledContent(model.t("Smart Scheduling", "智能调度")) {
                            Button([arch, model.t("Minimum ", "最低规格 ") + scheduling.minimumSize(model.status)].filter { !$0.isEmpty }.joined(separator: " · ")) {
                                model.navigate(.repository)
                            }
                        }
                    } else {
                        LabeledContent(model.t("Default runner", "默认 Runner"), value: [arch, guestSize(model.status)].filter { !$0.isEmpty }.joined(separator: " · "))
                    }
                    LabeledContent(model.t("Branch policy", "分支策略")) {
                        Button(model.status.flag("trusted_branches") ? model.t("Trusted branches and PRs", "可信分支和 PR") : model.t("Default branch only", "仅默认分支")) {
                            model.navigate(.repository)
                        }
                    }
                    LabeledContent(model.t("Paired devices", "已配对设备"), value: model.status.value("device_count"))
                    if let current {
                        LabeledContent(model.t("Runner Pool", "Runner 池")) {
                            Button(model.poolName(current.poolID)) { model.navigate(.pools) }
                        }
                        if !paused { capacity(current) }
                    }
                    LabeledContent(model.t("Active assignments", "正在执行的租约"),
                                   value: current?.record.value("active_leases") ?? model.status.value("active_leases"))
                    if model.connections.count > 1 {
                        LabeledContent(model.t("Active across all repositories", "所有仓库执行中的租约"), value: model.status.value("active_leases"))
                    }
                } else {
                    Text(model.t("Connect a private GitHub repository to start scheduling jobs on your devices.", "连接私有 GitHub 仓库后，即可把任务分配到你的设备。"))
                    Button(model.t("Connect Repository…", "连接仓库…")) {
                        model.navigate(model.githubApps.isEmpty ? .github : .repository)
                    }.buttonStyle(.borderedProminent)
                }
            }
            if configured {
                Section {
                    let pending = paused ? [] : DataRow.make(queue.rows("jobs"))
                    if paused, let current {
                        if current.draining {
                            EmptyLine(icon: "hourglass", text: model.t("Waiting for cleanup before disconnecting.", "等待清理完成后断开连接。"))
                        } else if current.githubPaused {
                            LabeledContent(model.t("GitHub connection paused", "GitHub 连接已暂停")) {
                                Button(model.t("Manage Connection…", "管理连接…")) { model.navigate(.github) }
                            }
                        } else {
                            LabeledContent(model.t("New assignments paused", "已暂停分配新任务")) {
                                Button(model.t("Resume", "恢复")) { model.connectionAction("resume", current) }
                                    .disabled(model.busy)
                            }
                        }
                    } else if !queue.value("warning").isEmpty {
                        Label(queue.value("warning"), systemImage: "exclamationmark.triangle")
                    } else if queue["jobs"] == nil || queue.value("observed_at").hasPrefix("0001-") {
                        Text(model.t("Waiting for queue information", "等候队列信息")).foregroundStyle(.secondary)
                    } else if pending.isEmpty {
                        EmptyLine(icon: "checkmark.circle", text: model.t("No jobs waiting", "没有待分配任务"))
                    }
                    ForEach(pending) { row in
                        VStack(alignment: .leading, spacing: 4) {
                            GitHubLink(title: row.record.value("name"), destination: row.record.value("url"))
                            Text([row.record.value("workflow"), jobArchitecture(row.record.value("arch"), model), guestSize(row.record, prefix: model.t("Needs ", "需要 "))].filter { !$0.isEmpty }.joined(separator: " · ")).font(.caption).foregroundStyle(.secondary)
                            Text([row.record.value("branch"), row.record.value("event"), localDate(row.record.value("created_at"))]
                                .filter { !$0.isEmpty }.joined(separator: " · ")).font(.caption).foregroundStyle(.secondary)
                            Text(row.record.value("reason")).textSelection(.enabled)
                            queueAction(row.record)
                        }
                    }
                    if !paused && !queue.value("observed_at").isEmpty && !queue.value("observed_at").hasPrefix("0001-") {
                        Text(model.t("Last successful check  ", "最近成功检查  ") + localDate(queue.value("observed_at")))
                            .font(.caption).foregroundStyle(.secondary)
                    }
                    if !paused && !queue.value("policy_warning").isEmpty { Text(queue.value("policy_warning")).foregroundStyle(.secondary) }
                    if !paused && queue.flag("truncated") { Text(model.t("GitHub returned a partial queue.", "GitHub 仅返回了部分排队任务。")).foregroundStyle(.secondary) }
                } header: {
                    HStack {
                        Text(model.t("Queue", "队列")); Spacer()
                        Button { model.perform("queue") } label: { Image(systemName: "arrow.clockwise") }
                            .accessibilityLabel(model.t("Refresh queue", "刷新队列")).disabled(model.busy || paused)
                    }
                }
                Section(model.t("End-to-end smoke test", "全流程验收")) {
                    if !hasMembers || paused {
                        Text(paused ? model.t("Resume the repository and its connection to run a test.", "请恢复仓库和 GitHub 连接后再验收。")
                             : model.t("Pair a device and assign it to this repository’s pool before running a test.", "请先配对设备并分配到此仓库的设备池。"))
                            .font(.callout).foregroundStyle(.secondary)
                    }
                    Picker(model.t("Architecture", "架构"), selection: $testArch) {
                        Text(model.t("Automatic", "自动选择")).tag("auto"); Text("ARM64").tag("arm64"); Text("x64").tag("x64")
                    }
                    HStack {
                        Button(model.t("Run Test", "运行验收")) { model.perform("smoke-run", ["arch": testArch]) }
                            .disabled(model.busy || paused || !hasMembers || ["running","pending_cleanup"].contains(smoke.value("status")))
                        Button(model.t("Check Workflow…", "检查工作流…")) {
                            showingSmokeSetup = true; model.perform("smoke-setup")
                        }.disabled(model.busy || current?.githubPaused == true)
                        if !smoke.value("check_id").isEmpty {
                            Button { model.perform("smoke") } label: { Image(systemName: "arrow.clockwise") }.accessibilityLabel(model.t("Refresh test", "刷新验收")).disabled(model.busy)
                        }
                    }
                    if !smoke.value("label").isEmpty { Text(smoke.value("label")).fontWeight(.medium) }
                    if !smoke.value("summary").isEmpty { Text(smoke.value("summary")).foregroundStyle(.secondary) }
                    ForEach(DataRow.make(smoke.rows("stages"), key: "name")) { stage in
                        LabeledContent {
                            Text(stage.record.value("detail")).font(.caption).foregroundStyle(.secondary)
                        } label: {
                            Label(stage.record.value("name"), systemImage: stage.record.flag("seen") ? "checkmark.circle.fill" : "circle")
                        }
                    }
                    GitHubLink(title: model.t("View run on GitHub", "在 GitHub 查看运行"), destination: smoke.value("run_url"))
                }
            }
        }.formStyle(.grouped)
        .sheet(isPresented: $showingSmokeSetup) { SmokeSetupSheet(model: model) }
        .sheet(item: $workflowShortcut) { file in WorkflowSheet(model: model, initialFile: file.id.isEmpty ? nil : file) }
    }

    @ViewBuilder private func queueAction(_ record: Record) -> some View {
        let target = record.value("action_url"), title = record.value("action_label")
        if !title.isEmpty {
            if target.hasPrefix("https://") { GitHubLink(title: title, destination: target) }
            else if target.contains("pool") { Button(title) { model.navigate(.pools) } }
            else if target.contains("invite") || target.contains("device") { Button(title) { model.navigate(.devices) } }
            else if target.hasPrefix("/workflows/connect") {
                Button(title) {
                    let id = URLComponents(string: target)?.queryItems?.first(where: { $0.name == "id" })?.value ?? ""
                    workflowShortcut = DataRow(id: id, record: ["name":record.value("workflow")])
                }.disabled(model.busy)
            } else if target.contains("repo-setup") { Button(title) { model.navigate(.repository) } }
        }
    }
}

private struct SmokeSetupSheet: View {
    @ObservedObject var model: NativePanelModel
    @Environment(\.dismiss) private var dismiss
    private var info: Record { model.lastCommand == "smoke-setup" ? model.result : [:] }
    var body: some View {
        VStack(alignment: .leading, spacing: 16) {
            Text(model.t("Smoke workflow", "验收工作流")).font(.title2).bold()
            Text(".github/workflows/smoke.yml").font(.body.monospaced()).textSelection(.enabled)
            if info.isEmpty || model.busy || !model.errorMessage.isEmpty {
                if !model.errorMessage.isEmpty { Text(model.errorMessage).foregroundStyle(.red).textSelection(.enabled) }
                if model.busy { ProgressView() }
                else { Button(model.t("Check Again", "重新检查")) { model.perform("smoke-setup") } }
            } else {
                LabeledContent(model.t("Status", "状态"), value: stateName(info.value("status"), model))
                Button(model.t("Check Again", "重新检查")) { model.perform("smoke-setup") }
                if !info.value("branch").isEmpty { LabeledContent(model.t("Branch", "分支"), value: info.value("branch")) }
                GitHubLink(title: model.t("Create prefilled workflow on GitHub", "在 GitHub 创建已预填的工作流"), destination: info.value("new_file_url"))
                GitHubLink(title: model.t("View workflow on GitHub", "在 GitHub 查看工作流"), destination: info.value("file_url"))
                if !info.value("template").isEmpty {
                    HStack {
                        Button(model.t("Copy YAML", "复制 YAML")) { copyText(info.value("template")) }
                        Button(model.t("Save YAML…", "导出 YAML…")) { saveText(info.value("template"), named: "smoke.yml", type: .yaml) }
                    }
                }
            }
            HStack { Spacer(); Button(model.t("Done", "完成")) { dismiss() }.keyboardShortcut(.defaultAction) }
        }.padding(24).frame(width: 460)
    }
}

private struct JobInsightsPanel: View {
    @ObservedObject var model: NativePanelModel
    let report: Record
    private var savings: Record { report["savings"] as? Record ?? [:] }
    private var insights: Record { report["insights"] as? Record ?? [:] }
    private var total: String { String(format: "US$%.3f", (savings["estimated_usd"] as? NSNumber)?.doubleValue ?? 0) }

    @ViewBuilder private func timing(_ key: String, _ label: String) -> some View {
        if let item = insights[key] as? Record {
            LabeledContent(label) {
                Text([item.value("workflow"), item.value("name"), item.value("arch")].joined(separator: " / ")).lineLimit(1)
                Text(item.value("median_seconds") + " s · n=" + item.value("samples")).monospacedDigit().fontWeight(.medium)
            }
        }
    }

    var body: some View {
        if !savings.isEmpty {
            DisclosureGroup {
                VStack(alignment: .leading, spacing: 6) {
                    Text(model.t("Estimated GitHub-hosted Linux value at the same runtime. Rounded up per job. Excludes plan allowances, local costs and unmatched jobs.",
                                 "按相同时长的 GitHub 托管 Linux 标价估算，逐任务向上取整。未扣除免费额度和本机成本，不含未匹配任务。"))
                        .foregroundStyle(.secondary)
                    Text("x64 · " + savings.value("x64_minutes") + " min × $0.006    ARM64 · " + savings.value("arm64_minutes") + " min × $0.005")
                    if savings.flag("history_at_limit") || savings.value("excluded") != "0" {
                        Text(model.t("History may be incomplete. Unpriced jobs", "历史可能不完整。无法估价的任务数") + " " + savings.value("excluded")).foregroundStyle(.orange)
                    }
                    Divider()
                    Text(model.t("Slowest stages by median time", "各阶段中位耗时最长的任务")).fontWeight(.medium)
                    timing("longest_wait", model.t("Created to started", "创建至开始"))
                    timing("longest_setup", model.t("VM preparation", "虚拟机准备"))
                    timing("longest_run", model.t("Execution", "任务执行"))
                    Text(model.t("Each row needs three successes for the same workflow, job and architecture. Waiting can include VM preparation and dependencies.",
                                 "同工作流、任务和架构至少成功三次才会显示。等待时间可能包含虚拟机准备和前置依赖。")).foregroundStyle(.secondary)
                    Text(model.t("Passed on retry", "重跑后通过") + "  " + insights.value("passed_on_retry"))
                }.font(.callout).padding(.vertical, 8).textSelection(.enabled)
            } label: {
                HStack {
                    Label(model.t("30 days · Hosted equivalent", "近 30 天 · 托管等值"), systemImage: "chart.bar")
                    Text(total).fontWeight(.semibold).monospacedDigit()
                    Spacer()
                    Text(savings.value("jobs") + model.t(" jobs · ", " 个任务 · ") + savings.value("minutes") + " min").foregroundStyle(.secondary)
                }
            }.padding(.horizontal).padding(.bottom, 10)
        }
    }
}

private struct WorkflowOptions: View {
    @ObservedObject var model: NativePanelModel
    @Binding var hosted: Bool
    @Binding var smart: Bool
    let trustedBranches: Bool
    @State private var matrixExample = false
    @Binding var docker: Bool
    @State private var selected = "npm"
    @State private var copied = ""
    private var routing: Record { model.status["hosted"] as? Record ?? [:] }
    private var recipes: [DataRow] { DataRow.make(model.datasets["cache"]?.rows("recipes") ?? []) }

    private func snippet(_ source: String, _ label: String) -> some View {
        VStack(alignment: .leading, spacing: 6) {
            ScrollView([.horizontal, .vertical]) {
                Text(source).font(.system(.caption, design: .monospaced)).textSelection(.enabled).fixedSize().padding(9)
            }.frame(height: source.contains("\n") ? 160 : 50).background(.quaternary, in: RoundedRectangle(cornerRadius: 7))
            Button(copied == source ? model.t("Copied", "已复制") : label) {
                copyText(source)
                copied = source
                DispatchQueue.main.asyncAfter(deadline: .now() + 2) { if copied == source { copied = "" } }
            }
        }
    }

    private var target: String {
        switch routing.value("target") {
        case "local": return "sparemill"
        case "arm64": return "ubuntu-24.04-arm"
        case "x64": return "ubuntu-24.04"
        default: return model.t("Waiting for sync", "等待同步")
        }
    }

    private var smartSection: some View {
        Section(model.t("Smart Fallback", "智能兜底")) {
            Toggle(model.t("Run locally when ready, otherwise use GitHub-hosted Linux", "本地 Runner 未就绪时改用 GitHub 托管 Linux"), isOn: $smart)
            Text(model.t("Each routing job runs on ubuntu-latest. If Coordinator is offline, a PR is ineligible or no local runner is ready in time, the test runs there too. Both can use paid GitHub minutes.",
                         "每次路由都在 ubuntu-latest 上执行。如果管理端离线、PR 不符合接单条件或本地 Runner 未能按时就绪，测试也会在 GitHub 上运行。两者都可能消耗付费分钟。"))
                .font(.callout).foregroundStyle(.secondary)
            if smart {
                Text(model.t("Grant the GitHub App or token read/write access to Commit statuses and read access to Contents on this private repository. No Variables access is needed. Verify and save, then update your workflow.",
                             "请为私库的 GitHub App 或令牌授予 Commit statuses 读写和 Contents 只读权限，无需 Variables 权限。验证并保存后，请修改工作流。"))
                Picker(model.t("Workflow example", "工作流示例"), selection: $matrixExample) {
                    Text(model.t("Single job", "单个任务")).tag(false)
                    Text(model.t("Eight-job matrix", "8 分片矩阵")).tag(true)
                }.pickerStyle(.segmented)
                Text(model.t("Merge route into jobs. Keep your existing job name, steps, dependencies, PR restrictions and branch filters. The default wait is 120 seconds.",
                             "将 route 合并到 jobs 中，保留现有任务名称、步骤、依赖、PR 限制和分支筛选条件。默认等待 120 秒。"))
                    .font(.callout).foregroundStyle(.secondary)
                Text(model.t("Give each job or fully parallel matrix its own route. For multiple routes, set a unique key for each. Add the job’s existing dependencies to route too. Avoid delayed approvals and max-parallel. A full rerun requests fresh runners. Rerunning a shard without its route uses GitHub-hosted Linux.",
                             "每个任务或完全并行的矩阵单独使用一个路由。多个路由应分别设置不同的 key。请给路由也加上原任务的依赖，避免等待审批或设置 max-parallel。完整重跑会重新申请设备。单独重跑分片时，若路由未重跑，该分片会交给 GitHub 托管。"))
                    .font(.callout).foregroundStyle(.secondary)
                if matrixExample {
                    Text(model.t("Set slots to the number of shards (1–16). After the first runner is ready, the route allows up to 10 seconds for others within the same time limit.",
                                 "将 slots 设为分片数（1–16）。第一台 Runner 就绪后，路由最多再等 10 秒，不延长总时限。"))
                        .font(.callout).foregroundStyle(.secondary)
                }
                if !model.status.flag("smart_fallback") || model.status.flag("trusted_branches") != trustedBranches {
                    Label(model.t("Verify and save first to generate YAML for this branch policy.",
                                  "请先验证并保存，再复制与当前分支策略匹配的 YAML。"), systemImage: "info.circle")
                } else {
                    if !trustedBranches {
                        Text(model.t("PRs go directly to GitHub. Enable trusted branches and PRs above to allow eligible PRs locally.",
                                     "PR 将直接走 GitHub 托管。如需在本地运行符合条件的 PR，请在上方启用可信分支和 PR。"))
                            .font(.callout).foregroundStyle(.secondary)
                    }
                    snippet(model.status.value(matrixExample ? "smart_fallback_matrix_yaml" : "smart_fallback_yaml"), model.t("Copy workflow example", "复制工作流示例"))
                }
            }
            if smart || model.status.flag("smart_fallback") {
                Text(model.t("To run locally again, remove route and its dependency and restore runs-on: sparemill. Turning off this switch alone leaves routed jobs on GitHub.",
                             "如需恢复纯本地运行，请移除 route 任务和对应依赖，改回 runs-on: sparemill。仅关闭此开关会让使用路由的任务走 GitHub 托管。"))
                    .font(.callout).foregroundStyle(.secondary)
            }
        }
    }

    var body: some View {
        smartSection
        Section(model.t("GitHub-hosted fallback via repository variable", "通过仓库变量启用 GitHub 托管兜底")) {
            Toggle(model.t("Use GitHub-hosted Linux when this pool has no capacity", "本池无可用容量时使用 GitHub 托管 Linux"), isOn: $hosted)
            if routing.flag("enabled") {
                LabeledContent(model.t("Last synced destination", "上次同步去向"), value: target)
                if !routing.value("error").isEmpty { Text(routing.value("error")).foregroundStyle(.orange) }
            }
            if hosted {
                Text(model.t("Grant the GitHub App or token Variables read and write access. Choose a default architecture and up to 2 vCPUs and 8192 MiB. Auto Architecture uses x64 for hosted jobs.",
                             "为 GitHub App 或令牌授予 Variables 读写权限。选定默认架构和规格，上限为 2 vCPU、8192 MiB。选择「自动选择架构」时，托管任务使用 x64。"))
                Text(model.t("Click Verify and Save. Coordinator creates SPAREMILL_HOSTED if missing, sets it to local initially and manages it automatically. The workflow only reads it. Keep event and branch checks when replacing runs-on. Literal sparemill labels stay local.",
                             "点「验证并保存」。管理端会自动创建缺失的 SPAREMILL_HOSTED 变量，先设为 local，之后自动维护。工作流只需读取该变量。替换 runs-on 时请保留分支和事件限制。固定 sparemill 标签始终在本地执行。"))
                snippet(routing.value("runs_on"), model.t("Copy runs-on", "复制 runs-on"))
                Label(model.t("New runs only. GitHub may bill for 2 vCPU / 8 GB Linux. An outage can leave SPAREMILL_HOSTED set to cloud. Stop Coordinator before setting it to local on GitHub.",
                              "仅影响新运行。GitHub 托管 Linux 为 2 vCPU / 8 GB，可能收费。断网后可能沿用云端设置。应先停用管理端，再到 GitHub 把 SPAREMILL_HOSTED 改为 local。"), systemImage: "exclamationmark.triangle").foregroundStyle(.orange)
                Text(model.t("GitHub → Settings → Secrets and variables → Actions → Variables. Never put a token there. Coordinator reports a conflict and preserves any unrecognized value.",
                             "可到 GitHub 仓库的 Settings → Secrets and variables → Actions → Variables 查看。请勿在此填写令牌。若已有值无法识别，管理端会提示冲突并保留原值。")).font(.callout).foregroundStyle(.secondary)
                GitHubLink(title: model.t("Open repository variables", "打开仓库变量"), destination: "https://github.com/" + model.status.value("repository") + "/settings/variables/actions")
            }
        }
        Section(model.t("Build cache", "构建缓存")) {
            Toggle(model.t("Prepare rootless Docker and Buildx in each VM", "为每台临时虚拟机准备无根 Docker 和 Buildx"), isOn: $docker)
            if docker {
                Text(model.t("Requires updated Runners. Adds setup time to every local job in this repository. Recommended minimum 2 vCPU and 4 GiB.",
                             "需要新版共享端。本仓库每个本地任务都会增加初始化时间。建议至少 2 vCPU 和 4 GiB。")).foregroundStyle(.secondary)
            }
            DisclosureGroup(model.t("Add cache steps to a workflow", "向工作流添加缓存步骤")) {
                Picker(model.t("Tool", "工具"), selection: $selected) {
                    ForEach(recipes) { recipe in Text(recipe.record.value("title")).tag(recipe.id) }
                }
                Text(model.t("Paste after checkout with persist-credentials set to false. Replace the corresponding install or build steps. Only default-branch pushes write. GitHub stores the cache and may charge for storage. Keep all secrets out.",
                             "在 checkout 中设置 persist-credentials 为 false，随后用以下步骤替换原有安装或构建步骤。仅默认分支推送时写入。GitHub 存储缓存，可能收费。不要缓存任何密钥。")).font(.callout)
                if selected == "docker" {
                    Text(model.t("Enable Docker above. Add a Dockerfile and exclude .git and secrets in .dockerignore. Builds a local image without publishing.",
                                 "请打开上方 Docker 开关，提供 Dockerfile，在 .dockerignore 排除 .git 和密钥。仅构建本地镜像，不推送。")).foregroundStyle(.secondary)
                }
                if let recipe = recipes.first(where: { $0.id == selected }) {
                    snippet(recipe.record.value("yaml"), model.t("Copy workflow steps", "复制工作流步骤"))
                }
            }
        }
    }
}

private struct CoordinatorJobs: View {
    @ObservedObject var model: NativePanelModel
    @State private var selection: DataRow.ID?
    private var report: Record { model.datasets["jobs"] ?? [:] }
    @State private var query = ""
    private var entries: [DataRow] { DataRow.make(report.rows("jobs"), key: "job_id") }
    private var jobs: [DataRow] {
        let term = query.trimmingCharacters(in: .whitespacesAndNewlines)
        if term.isEmpty { return entries }
        return entries.filter { row in
            let item = row.record
            let states = [stateName(item.value("status"), model), stateName(item.value("conclusion"), model)]
            let fields = ["job_id", "name", "workflow", "device", "arch", "status", "conclusion"].map { item.value($0) }
            return (states + fields).contains { $0.localizedCaseInsensitiveContains(term) }
        }
    }

    var body: some View {
        VStack(alignment: .leading, spacing: 0) {
            HStack {
                Text(model.t("Job history", "任务记录")).font(.headline)
                Spacer(minLength: 0)
                if !entries.isEmpty {
                    TextField(model.t("Job, device or result", "任务、设备或结果"), text: $query)
                        .textFieldStyle(.roundedBorder).frame(maxWidth: 240)
                    if !query.isEmpty {
                        Button { query = "" } label: { Image(systemName: "xmark.circle.fill") }
                            .buttonStyle(.plain).accessibilityLabel(model.t("Clear search", "清空搜索"))
                    }
                }
                Button { model.perform("jobs-export") } label: {
                    Label(model.t("Export all CSV…", "导出全部 CSV…"), systemImage: "square.and.arrow.up")
                }.disabled(!model.status.flag("configured") || model.busy || entries.isEmpty)
            }.padding()
            JobInsightsPanel(model: model, report: report)
            if !report.value("warning").isEmpty { Text(report.value("warning")).font(.callout).foregroundStyle(.secondary).padding(.horizontal) }
            if jobs.isEmpty {
                Spacer()
                if !model.status.flag("configured") {
                    Button(model.t("Connect a repository…", "连接仓库…")) { model.navigate(model.githubApps.isEmpty ? .github : .repository) }
                        .buttonStyle(.borderedProminent).frame(maxWidth: .infinity)
                } else if !entries.isEmpty {
                    EmptyLine(icon: "magnifyingglass", text: model.t("No matching jobs", "没有匹配的任务")).frame(maxWidth: .infinity)
                } else {
                    EmptyLine(icon: "clock", text: model.t("Local jobs appear here after a device accepts them.", "设备接单后，本地执行的任务会显示在这里。")).frame(maxWidth: .infinity)
                    Button(model.t("View queue and run a test", "查看队列和运行验收")) { model.navigate(.overview) }
                        .frame(maxWidth: .infinity)
                }
                Spacer()
            } else {
                Table(jobs, selection: $selection) {
                    TableColumn(model.t("Job", "任务")) { row in
                        VStack(alignment: .leading) {
                            Text(row.record.value("name")).lineLimit(1)
                            Text(row.record.value("workflow")).font(.caption).foregroundStyle(.secondary).lineLimit(1)
                        }.padding(.vertical, 3)
                    }.width(min: 120, ideal: 200)
                    TableColumn(model.t("Device", "设备")) { Text($0.record.value("device")).lineLimit(1) }.width(min: 65, ideal: 115)
                    TableColumn(model.t("Result", "结果")) { row in
                        VStack(alignment: .leading) {
                            Text(stateName(row.record.value("conclusion").isEmpty ? row.record.value("status") : row.record.value("conclusion"), model))
                            if let seconds = row.record["estimated_remaining_seconds"] as? Int {
                                Text(seconds > 0 ? model.t("~\(seconds)s left", "约剩 \(seconds) 秒") : model.t("Past median", "已达中位时长"))
                                    .font(.caption).foregroundStyle(.secondary)
                                    .help(model.t("Estimate from successful runs", "基于成功任务估算") + " · n=" + row.record.value("estimate_samples"))
                            }
                        }
                    }.width(min: 86, ideal: 114)
                    TableColumn(model.t("VM cleanup", "虚拟机回收")) { row in
                        Label(row.record.value("vm_deleted_at").isEmpty ? model.t("Awaiting receipt", "等待确认") : model.t("Confirmed", "已确认"),
                              systemImage: row.record.value("vm_deleted_at").isEmpty ? "clock" : "checkmark.circle")
                    }.width(min: 60, ideal: 125)
                }
                if let job = jobs.first(where: { $0.id == selection })?.record {
                    Divider()
                    Grid(alignment: .leading, horizontalSpacing: 16, verticalSpacing: 6) {
                        GridRow { Text(model.t("GitHub job", "GitHub 任务")); GitHubLink(title: "#"+job.value("job_id")+" · "+job.value("name"), destination: job.value("url")) }
                        GridRow { Text(model.t("Virtual machine", "虚拟机")); Text(jobArchitecture(job.value("arch"), model)+" · "+guestSize(job)) }
                        GridRow {
                            Text(model.t("Timing", "耗时"))
                            Text([("created_to_start_seconds", model.t("to start", "等待开始")), ("vm_preparation_seconds", model.t("VM setup", "准备")), ("job_run_seconds", model.t("execution", "执行"))]
                                .map { key, label in "\(label) \(job.value(key).isEmpty ? "—" : job.value(key) + " s")" }.joined(separator: " · "))
                        }
                        GridRow { Text(model.t("VM deleted", "删除时间")); Text(localDate(job.value("vm_deleted_at"))) }
                        if !job.value("retry_detail").isEmpty { GridRow { Text(model.t("Retry", "重试")); Text(job.value("retry_detail")) } }
                    }.font(.callout).textSelection(.enabled).padding()
                }
            }
            if !report.value("last_synced_at").isEmpty {
                Divider()
                Text(model.t("Last synced", "最近同步") + "  " + localDate(report.value("last_synced_at"))).font(.caption).foregroundStyle(.secondary).padding(9)
            }
        }
        .onChange(of: model.resultRevision) { _, _ in
            if model.lastCommand == "jobs-export", let text = model.result["content"] as? String {
                saveText(text, named: "sparemill-jobs.csv", type: .commaSeparatedText)
            }
        }
    }
}

private struct CoordinatorDevices: View {
    @ObservedObject var model: NativePanelModel
    @State private var inviteSheet = false
    @State private var issued: [DataRow] = []
    @State private var showIssued = false
    @State private var confirmRevoke: DataRow?
    @State private var revokeCommand = ""
    @State private var copiedID = ""
    private var devices: [DataRow] { model.devices }
    private var invitations: [DataRow] { DataRow.make((model.datasets["invites"] ?? [:]).rows("invites")) }

    var body: some View {
        Form {
            Section {
                if devices.isEmpty { EmptyLine(icon: "desktopcomputer", text: model.t("No devices paired", "还没有已配对设备")) }
                ForEach(devices) { row in
                    HStack(spacing: 12) {
                        Image(systemName: "desktopcomputer").font(.title2).foregroundStyle(.secondary)
                        VStack(alignment: .leading, spacing: 4) {
                            Text(row.record.value("name")).fontWeight(.medium)
                            Text([stateName(row.record.value("state"), model), row.record.value("arch").uppercased(), row.record.value("sharing_reason")].filter { !$0.isEmpty }.joined(separator: " · "))
                                .font(.caption).foregroundStyle(.secondary)
                            let capacity = deviceCapacity(row.record, model)
                            if !capacity.isEmpty {
                                Text(capacity).font(.caption.monospacedDigit()).foregroundStyle(.secondary)
                            }
                            if let reason = (model.datasets["readiness"]?["blockers"] as? [String:String])?[row.id],
                               reason != row.record.value("state") {
                                Text(model.status.value("repository") + " · " + stateName(reason, model))
                                    .font(.caption).foregroundStyle(.orange)
                            }
                            if !row.record.value("last_seen").isEmpty {
                                Text(model.t("Last seen ", "最近连接 ") + localDate(row.record.value("last_seen")))
                                    .font(.caption).foregroundStyle(.secondary)
                            }
                            let memberships = model.pools.filter { $0.devices.contains(row.id) }.map(\.name)
                            if !memberships.isEmpty {
                                Text(memberships.joined(separator: ", ")).font(.caption).foregroundStyle(.secondary)
                            }
                        }
                        Spacer()
                        Menu {
                            Button(model.t("Revoke device access…", "撤销设备访问…"), role: .destructive) {
                                revokeCommand = "revoke"; confirmRevoke = row
                            }
                        } label: { Image(systemName: "ellipsis.circle") }
                        .menuStyle(.borderlessButton).fixedSize().accessibilityLabel(model.t("Device actions", "设备操作"))
                    }.padding(.vertical, 3)
                }
                if !model.status.flag("configured") {
                    Button(model.t("Connect a repository to invite devices…", "先连接仓库，再邀请设备…")) {
                        model.navigate(model.githubApps.isEmpty ? .github : .repository)
                    }.buttonStyle(.borderedProminent)
                } else {
                    Button { model.errorMessage = ""; inviteSheet = true } label: {
                        Label(model.t("Invite Devices…", "邀请设备…"), systemImage: "plus")
                    }.buttonStyle(.borderedProminent).disabled(model.busy)
                }
                Button(model.t("Manage Runner Pools…", "管理 Runner 池…")) { model.navigate(.pools) }
            } header: { Text(model.t("Paired devices", "已配对设备")) }
            Section(model.t("Invitations", "邀请")) {
                if invitations.isEmpty { EmptyLine(icon: "envelope", text: model.t("No invitations", "暂无邀请")) }
                ForEach(invitations) { row in
                    HStack {
                        VStack(alignment: .leading, spacing: 3) {
                            Text(row.record.value("recipient").isEmpty ? model.t("Invitation", "邀请")+" "+String(row.id.prefix(6)) : row.record.value("recipient"))
                            Text(stateName(row.record.value("status"), model) + (row.record.value("device_name").isEmpty ? "" : " · "+row.record.value("device_name")))
                                .font(.caption).foregroundStyle(.secondary)
                        }
                        Spacer()
                        if row.record.value("status") != "used" {
                            Menu {
                                Button(model.t("Reissue", "重新签发")) { model.perform("invite-reissue", ["id":row.id]) }
                                if row.record.value("status") == "pending" {
                                    Button(model.t("Revoke…", "撤销…"), role: .destructive) { revokeCommand = "invite-revoke"; confirmRevoke = row }
                                }
                            } label: { Image(systemName: "ellipsis.circle") }.menuStyle(.borderlessButton).fixedSize()
                                .accessibilityLabel(model.t("Invitation actions", "邀请操作")).disabled(model.busy)
                        }
                    }
                }
            }
        }.formStyle(.grouped)
        .sheet(isPresented: $inviteSheet, onDismiss: { if !issued.isEmpty { showIssued = true } }) { InviteSheet(model: model) }
        .sheet(isPresented: $showIssued, onDismiss: {
            issued = []; copiedID = ""
            if ["invite", "invite-reissue"].contains(model.lastCommand) { model.result = [:] }
        }) {
            VStack(alignment: .leading, spacing: 15) {
                Text(model.t("Invitations ready", "邀请已生成")).font(.title2.bold())
                Text(model.t("Send each person their own single-use invitation. It expires in 10 minutes.", "请私下将每份一次性邀请分别发给对应员工。邀请在 10 分钟后过期。")).foregroundStyle(.secondary)
                ScrollView {
                    VStack(alignment: .leading, spacing: 12) {
                        ForEach(issued) { row in
                            let line = invitationText(row.record)
                            HStack {
                                Text(row.record.value("recipient").isEmpty ? model.t("Invitation", "邀请")+" "+String(row.id.prefix(6)) : row.record.value("recipient"))
                                Spacer()
                                Button(copiedID == row.id ? model.t("Copied", "已复制") : model.t("Copy invitation", "复制邀请")) {
                                    copyText(line); copiedID = row.id
                                }.disabled(line.isEmpty)
                            }
                        }
                    }
                }.frame(maxHeight: 260)
                HStack { Spacer(); Button(model.t("Done", "完成")) { showIssued = false }.keyboardShortcut(.defaultAction) }
            }.padding(24).frame(width: 470)
        }
        .alert(model.t("Revoke access?", "撤销访问权限？"), isPresented: Binding(get: { confirmRevoke != nil }, set: { if !$0 { confirmRevoke = nil } }), presenting: confirmRevoke) { row in
            Button(model.t("Revoke", "撤销"), role: .destructive) { model.perform(revokeCommand, ["id":row.id]); confirmRevoke = nil }
            Button(model.t("Cancel", "取消"), role: .cancel) { confirmRevoke = nil }
        } message: { row in
            if revokeCommand == "revoke" {
                Text(model.t("This device will need a new invitation to accept more jobs.", "这台设备将需要新的邀请才能再次接单。")+" "+row.record.value("name"))
            } else { Text(model.t("This invitation can no longer be used.", "此邀请将不能再用于配对。")) }
        }
        .onChange(of: model.resultRevision) { _, _ in
            guard ["invite","invite-reissue"].contains(model.lastCommand) else { return }
            issued = DataRow.make(model.result.rows("invites"))
            if inviteSheet { inviteSheet = false } else { showIssued = !issued.isEmpty }
        }
    }

    private func invitationText(_ row: Record) -> String {
        if !row.value("text").isEmpty { return row.value("text") }
        guard !row.value("code").isEmpty else { return "" }
        return [row.value("address"), row.value("code")].filter { !$0.isEmpty }.joined(separator: " ")
    }
}

private struct InviteSheet: View {
    @ObservedObject var model: NativePanelModel
    @Environment(\.dismiss) private var dismiss
    @State private var mode = "team"
    @State private var address = ""
    @State private var names = ""
    @State private var count = 1
    @State private var namedBatch = false
    @State private var confirmServe = false
    @State private var verifiedAddress = ""
    @State private var networkNote = ""
    @State private var needsApproval = false

    private var endpoint: String { address.trimmingCharacters(in: .whitespacesAndNewlines) }
    private var recipientCount: Int {
        names.split(whereSeparator: { $0.isNewline }).filter { !$0.trimmingCharacters(in: .whitespaces).isEmpty }.count
    }

    private func check(_ action: String, _ fields: [String: String] = [:]) {
        verifiedAddress = ""
        networkNote = ""
        needsApproval = false
        model.perform(action, fields)
    }

    @ViewBuilder private var companyAddress: some View {
        TextField(model.t("Coordinator URL", "Coordinator 地址"), text: Binding(
            get: { address },
            set: { address = $0; networkNote = ""; verifiedAddress = ""; needsApproval = false; model.errorMessage = "" }
        ), prompt: Text("https://ci.example.com"))
            .disabled(model.busy)
        Text(model.t("Use your company’s HTTPS address. Its proxy must forward to 127.0.0.1:8787 on this Mac. We check the address before creating invitations.",
                     "填写公司内网或 VPN 的 HTTPS 地址。代理应转发到本机 127.0.0.1:8787。生成邀请前会自动检查。"))
            .font(.callout).foregroundStyle(.secondary)
        Button(model.t("Check address", "检查地址")) { check("check-address", ["address": endpoint]) }
            .disabled(model.busy || endpoint.isEmpty)
        if !verifiedAddress.isEmpty && endpoint == verifiedAddress && model.errorMessage.isEmpty {
            Label(model.t("This address reaches this Coordinator. Employees still need network access.",
                          "地址已连到这台 Coordinator。员工设备仍需有网络访问权限。"), systemImage: "checkmark.circle.fill")
                .foregroundStyle(.green)
        }
        if !networkNote.isEmpty { Text(networkNote).foregroundStyle(.secondary) }
        DisclosureGroup(model.t("Use installed Tailscale (optional)", "使用已安装的 Tailscale（可选）")) {
            HStack {
                Button(model.t("Detect Tailscale address", "检测 Tailscale 地址")) { check("suggest-address") }
                Button(model.t("Set up Serve…", "配置 Serve…")) { confirmServe = true }
            }.disabled(model.busy)
            if needsApproval {
                Text(model.t("Ask a Tailscale administrator to enable MagicDNS and HTTPS, then retry setup.",
                             "请 Tailscale 管理员启用 MagicDNS 和 HTTPS，然后重新配置。"))
                Link(model.t("Open Tailscale DNS settings", "打开 Tailscale DNS 设置"),
                     destination: URL(string: "https://login.tailscale.com/admin/dns")!)
            }
        }
        .alert(model.t("Enable Tailscale Serve on this Mac?", "在本机开启 Tailscale Serve？"), isPresented: $confirmServe) {
            Button(model.t("Enable Serve", "开启 Serve")) { check("setup-serve", ["confirmed":"true"]) }
            Button(model.t("Cancel", "取消"), role: .cancel) {}
        } message: {
            Text(model.t("Allow devices permitted by your tailnet to reach only the device API over HTTPS. This route stays on after you quit. Certificate logs may show this Mac’s DNS name. Existing routes are preserved.",
                         "允许有权限的 Tailscale 设备通过 HTTPS 访问设备 API。退出后转发仍然有效。证书公开日志可能包含本机域名。保留现有转发设置。"))
        }
    }

    private func receiveNetworkResult() {
        guard ["check-address", "setup-serve", "suggest-address"].contains(model.lastCommand) else { return }
        needsApproval = model.result.value("state") == "approval"
        let found = model.result.value("address")
        if !found.isEmpty {
            address = found
            verifiedAddress = model.result.value("verified") == "true" ? found : ""
            networkNote = model.result.value("check_error")
            if !networkNote.isEmpty && model.lastCommand == "setup-serve" {
                networkNote += model.t(" Serve is configured. If the certificate is new, wait a moment and check the address again.",
                                       " Serve 已配置。首次签发证书可能需要一点时间，请稍后再检查地址。")
            }
        } else if model.lastCommand == "suggest-address" {
            networkNote = model.t("No matching mapping found. Set up Serve here or enter a company HTTPS address.",
                                  "未检测到匹配的转发。可在这里配置 Serve，或填写公司的 HTTPS 地址。")
        }
    }

    var body: some View {
        VStack(alignment: .leading) {
            Text(model.t("Invite devices", "邀请设备")).font(.title2.bold()).padding([.horizontal,.top])
            Form {
                Picker(model.t("Connection", "连接"), selection: $mode) {
                    Text(model.t("Company network", "公司内网")).tag("team")
                    Text(model.t("This Mac", "这台 Mac")).tag("local")
                    Text(model.t("Pairing code only", "仅配对码")).tag("code")
                }
                if mode == "team" { companyAddress }
                if mode == "local" {
                    Text(model.t("Paste this invitation into Runner on this Mac. Other Macs need a company network invitation.",
                                 "在这台 Mac 上打开 Runner 并粘贴邀请。其他设备请使用「公司内网」邀请。"))
                        .font(.callout).foregroundStyle(.secondary)
                }
                if mode == "code" {
                    Text(model.t("Give the employee the address separately. This option skips the address check.",
                                 "请另外提供地址给员工。此方式跳过地址检查。")).foregroundStyle(.secondary)
                }
                Toggle(model.t("Name each recipient", "逐个填写收件人"), isOn: $namedBatch)
                if namedBatch {
                    VStack(alignment: .leading) {
                        Text(model.t("One recipient per line", "每行一位收件人") + "  \(recipientCount) / 50")
                            .foregroundStyle(recipientCount > 50 ? Color.orange : Color.secondary)
                        TextEditor(text: $names).frame(minHeight: 68)
                    }
                } else { Stepper(model.t("Invitations", "邀请数量")+"  \(count)", value: $count, in: 1...50) }
            }.formStyle(.grouped).disabled(model.busy)
            if !model.errorMessage.isEmpty { Text(model.errorMessage).foregroundStyle(.red).padding(.horizontal) }
            HStack {
                if model.busy { ProgressView().controlSize(.small) }
                Spacer(); Button(model.t("Cancel", "取消")) { dismiss() }.keyboardShortcut(.cancelAction).disabled(model.busy)
                Button(model.t("Create invitations", "创建邀请")) {
                    var fields = ["mode":mode]
                    if mode == "team" { fields["address"] = address.trimmingCharacters(in: .whitespacesAndNewlines) }
                    if namedBatch { fields["recipients"] = names } else { fields["count"] = String(count) }
                    model.perform("invite", fields)
                }.keyboardShortcut(.defaultAction).disabled(model.busy || (mode == "team" && endpoint.isEmpty) || (namedBatch && !(1...50).contains(recipientCount)))
            }.padding([.horizontal,.bottom])
        }.frame(width: 540, height: 550)
        .interactiveDismissDisabled(model.busy)
        .onChange(of: mode) { _, _ in model.errorMessage = "" }
        .onAppear { address = model.status.value("address") }
        .onChange(of: model.resultRevision) { _,_ in receiveNetworkResult() }
    }
}

// MARK: - Runner Pools

private struct RunnerPool: Identifiable, Equatable {
    let id: String
    let name: String
    let devices: Set<String>

    init(_ row: Record = [:]) {
        id = row.value("id")
        name = row.value("name")
        devices = Set(row["devices"] as? [String] ?? [])
    }
}

private extension NativeConnection {
    var poolID: String { record.value("pool_id") }
    var githubPaused: Bool { record.flag("github_paused") }
    var unavailable: Bool { paused || draining || githubPaused }
}

private extension NativePanelModel {
    var devices: [DataRow] { DataRow.make((datasets["devices"] ?? [:]).rows("devices")) }
    var pools: [RunnerPool] { status.rows("pools").map(RunnerPool.init) }

    func poolName(_ id: String) -> String {
        switch id {
        case "all": return t("All devices", "所有设备")
        case "none": return t("No devices", "无设备")
        default: return pools.first { $0.id == id }?.name ?? t("Unavailable pool", "设备池不可用")
        }
    }

    func members(_ pool: RunnerPool) -> String {
        let rows = devices
        let counts = Dictionary(grouping: rows) { $0.record.value("name") }.mapValues(\.count)
        let names = rows.filter { pool.devices.contains($0.id) }.map { row in
            let name = row.record.value("name")
            return (counts[name] ?? 0) > 1 ? name + " (" + String(row.id.prefix(8)) + ")" : name
        }
        return names.isEmpty ? t("No members", "暂无成员") : names.joined(separator: ", ")
    }

    func repositoryCount(_ count: Int) -> String {
        t(count == 1 ? "1 repository" : "\(count) repositories", "\(count) 个仓库")
    }
}

private struct PoolAssignment: View {
    @ObservedObject var model: NativePanelModel
    let repository: NativeConnection
    @State private var proposed: RunnerPool?

    var body: some View {
        HStack {
            Text(repository.name).lineLimit(2).truncationMode(.middle).help(repository.name)
            Spacer()
            Menu {
                option("none")
                ForEach(model.pools) { pool in option(pool.id) }
                Divider()
                option("all")
            } label: {
                Text(model.poolName(repository.poolID))
                    .lineLimit(1).truncationMode(.middle)
            }
            .fixedSize(horizontal: false, vertical: true)
            .accessibilityLabel(model.t("Runner pool for ", "Runner 池 ") + repository.name)
            .disabled(model.busy || repository.draining)
        }
        .confirmationDialog(model.t("Change device access?", "更改设备访问权限？"),
                            isPresented: Binding(get: { proposed != nil }, set: { if !$0 { proposed = nil } }),
                            titleVisibility: .visible, presenting: proposed) { pool in
            Button(model.t("Apply", "应用")) {
                model.perform("pool-assign", ["id":repository.id, "pool_id":pool.id, "previous_pool_id":repository.poolID])
            }
            Button(model.t("Cancel", "取消"), role: .cancel) {}
        } message: { pool in
            Text(repository.name + "\n" + model.poolName(repository.poolID) + " → " + model.poolName(pool.id) + "\n\n" + scope(pool))
        }
        .onChange(of: repository.poolID) { _, _ in proposed = nil }
        .onChange(of: model.pools) { _, _ in proposed = nil }
    }

    private func option(_ id: String) -> some View {
        Button {
            proposed = model.pools.first { $0.id == id } ?? RunnerPool(["id": id])
        } label: {
            let name = model.poolName(id)
            if repository.poolID == id { Label(name, systemImage: "checkmark") }
            else { Text(name) }
        }.disabled(repository.poolID == id)
    }

    private func scope(_ pool: RunnerPool) -> String {
        switch pool.id {
        case "all":
            return model.t("Every paired device, including future devices, can receive new jobs from this repository.",
                           "所有已配对设备，包括将来配对的设备，都可以接收此仓库的新任务。")
        case "none":
            return model.t("No device will receive new jobs from this repository. Current jobs can finish.",
                           "没有设备会接收此仓库的新任务。正在运行的任务可继续完成。")
        default:
            return model.t("Only members of this pool can receive new jobs. Current members", "仅此池中的设备可接收新任务。当前成员") + "\n" + model.members(pool)
        }
    }
}

private struct CoordinatorPools: View {
    @ObservedObject var model: NativePanelModel
    @State private var editing: RunnerPool?
    @State private var deleting: RunnerPool?

    var body: some View {
        Form {
            Section {
                Text(model.t("Choose which paired devices can run each repository’s jobs. A device can belong to more than one pool. Changes apply to new jobs.",
                             "为各仓库指定可接单的已配对设备。同一台设备可加入多个池。变更只影响新任务。"))
                    .foregroundStyle(.secondary)
                HStack {
                    Button { edit(RunnerPool()) } label: {
                        Label(model.t("Create Pool…", "创建设备池…"), systemImage: "plus")
                    }.buttonStyle(.borderedProminent).disabled(model.busy)
                    Button(model.t("Devices & Invitations…", "设备与邀请…")) { model.navigate(.devices) }
                }
            }
            if !model.pools.isEmpty {
                Section(model.t("Pools", "设备池")) {
                    ForEach(model.pools) { pool in
                        let assigned = model.connections.filter { $0.poolID == pool.id }
                        HStack {
                            VStack(alignment: .leading, spacing: 5) {
                                Text(pool.name).fontWeight(.medium).textSelection(.enabled)
                                Text(model.members(pool)).font(.callout).foregroundStyle(.secondary)
                                Text(model.repositoryCount(assigned.count)).font(.caption).foregroundStyle(.secondary)
                            }
                            Spacer()
                            Button(model.t("Edit…", "编辑…")) { edit(pool) }
                            Menu {
                                Button(model.t("Delete Pool…", "删除设备池…"), role: .destructive) {
                                    deleting = pool
                                }.disabled(!assigned.isEmpty)
                            } label: { Image(systemName: "ellipsis.circle") }
                            .menuStyle(.borderlessButton).fixedSize().accessibilityLabel(model.t("Pool actions", "设备池操作"))
                            .help(assigned.isEmpty ? model.t("Pool actions", "设备池操作") : model.t("Move all repositories before deleting this pool.", "请先为所有关联仓库更换设备池，再删除此池。"))
                        }.padding(.vertical, 3).disabled(model.busy)
                    }
                }
            }
            Section {
                ForEach(model.connections) { item in
                    PoolAssignment(model: model, repository: item)
                }
                if model.connections.isEmpty {
                    Button(model.t("Add Repositories…", "添加仓库…")) { model.navigate(.repository) }
                }
            } header: {
                Text(model.t("Repository access", "仓库访问权限"))
            } footer: {
                Text(model.t("New repositories start with no devices. All devices includes Macs paired in the future.",
                             "新仓库默认没有可用设备。「所有设备」也包括将来配对的 Mac。"))
            }
        }.formStyle(.grouped)
        .sheet(item: $editing) { pool in PoolEditor(model: model, pool: pool) }
        .confirmationDialog(model.t("Delete this pool?", "删除此设备池？"),
                            isPresented: Binding(get: { deleting != nil }, set: { if !$0 { deleting = nil } }),
                            titleVisibility: .visible, presenting: deleting) { pool in
            Button(model.t("Delete Pool", "删除设备池"), role: .destructive) {
                model.perform("pool-delete", ["id":pool.id, "previous_name":pool.name,
                                              "previous_devices":pool.devices.sorted().joined(separator: ",")])
            }
            Button(model.t("Cancel", "取消"), role: .cancel) {}
        } message: { pool in
            Text(pool.name + "\n" + model.t("Devices will stay paired.", "设备仍会保持配对。"))
        }
    }

    private func edit(_ pool: RunnerPool) {
        model.errorMessage = ""
        editing = pool
    }
}

private struct PoolEditor: View {
    @ObservedObject var model: NativePanelModel
    let pool: RunnerPool
    @Environment(\.dismiss) private var dismiss
    @State private var name = ""
    @State private var selected: Set<String> = []
    private var creating: Bool { pool.id.isEmpty }
    private var trimmed: String { name.trimmingCharacters(in: .whitespacesAndNewlines) }
    private var changed: Bool { !creating && !model.pools.contains(pool) }
    private var missing: Bool { !selected.isSubset(of: Set(model.devices.map(\.id))) }
    private var assigned: String { model.connections.filter { $0.poolID == pool.id }.map(\.name).joined(separator: ", ") }
    private var valid: Bool {
        !changed && !missing && !trimmed.isEmpty && trimmed.unicodeScalars.count <= 64 &&
            (creating || trimmed != pool.name || selected != pool.devices)
    }

    var body: some View {
        VStack(alignment: .leading, spacing: 12) {
            Text(creating ? model.t("Create Runner Pool", "创建 Runner 池") : model.t("Edit Runner Pool", "编辑 Runner 池"))
                .font(.title2.bold())
            LabeledContent(model.t("Pool name", "设备池名称")) {
                TextField(model.t("e.g. Design team", "例如，设计团队"), text: $name).textFieldStyle(.roundedBorder)
            }
            if !assigned.isEmpty {
                Text(model.t("Members can run jobs from ", "成员可运行以下仓库的任务 ") + assigned)
                    .foregroundStyle(.secondary).lineLimit(3).help(assigned)
            }
            Text(model.t("Paired devices · \(selected.count) selected", "已配对设备 · 已选 \(selected.count) 台")).font(.headline)
            List(model.devices) { row in
                Toggle(isOn: Binding(get: { selected.contains(row.id) }, set: { checked in
                    if checked { selected.insert(row.id) } else { selected.remove(row.id) }
                })) {
                    VStack(alignment: .leading, spacing: 3) {
                        Text(row.record.value("name")).fontWeight(.medium)
                        Text([String(row.id.prefix(8)), row.record.value("arch").uppercased(), stateName(row.record.value("state"), model)]
                            .filter { !$0.isEmpty }.joined(separator: " · "))
                            .font(.caption).foregroundStyle(.secondary)
                    }.padding(.vertical, 3)
                }.toggleStyle(.checkbox).help(row.id)
            }.listStyle(.bordered)
            .overlay {
                if model.devices.isEmpty {
                    EmptyLine(icon: "desktopcomputer", text: model.t("No paired devices. You can add members later.", "暂无已配对设备，可稍后再添加成员。"))
                }
            }
            if changed || missing {
                Text(model.t("This pool or a device changed. Reopen the editor to review the latest details.",
                             "设备池或设备已变更，请重新打开编辑窗口查看最新信息。")).foregroundStyle(.orange)
            } else if trimmed.unicodeScalars.count > 64 {
                Text(model.t("Use up to 64 characters.", "名称最多 64 个字符。")).foregroundStyle(.orange)
            } else if !model.errorMessage.isEmpty {
                Text(model.errorMessage).foregroundStyle(.orange).textSelection(.enabled)
            }
            HStack {
                Spacer()
                Button(model.t("Cancel", "取消")) { dismiss() }.keyboardShortcut(.cancelAction)
                Button(creating ? model.t("Create", "创建") : model.t("Save", "保存")) {
                    var fields = ["id":pool.id, "name":trimmed, "devices":selected.sorted().joined(separator: ",")]
                    if !creating {
                        fields["previous_devices"] = pool.devices.sorted().joined(separator: ",")
                        fields["previous_name"] = pool.name
                    }
                    model.perform("pool-save", fields)
                }.keyboardShortcut(.defaultAction).disabled(!valid)
            }
        }
        .disabled(model.busy)
        .padding(22).frame(width: 510, height: 410)
        .interactiveDismissDisabled(model.busy)
        .onAppear { name = pool.name; selected = pool.devices }
        .onChange(of: model.resultRevision) { _, _ in
            if model.lastCommand == "pool-save" { dismiss() }
        }
    }
}

private func repositoryParts(_ repo: String) -> [String] {
    var value = repo.trimmingCharacters(in: .whitespacesAndNewlines)
    let prefixes = ["https://github.com/", "github.com/", "git@github.com:"]
    if let prefix = prefixes.first(where: { value.lowercased().hasPrefix($0) }) {
        value.removeFirst(prefix.count)
        value = value.trimmingCharacters(in: CharacterSet(charactersIn: "/"))
        if value.hasSuffix(".git") { value.removeLast(4) }
    }
    let parts = value.trimmingCharacters(in: CharacterSet(charactersIn: "/")).components(separatedBy: "/")
    guard parts.count == 2, parts[0].range(of: "^[a-zA-Z0-9][a-zA-Z0-9-]*$", options: .regularExpression) != nil,
          parts[1].range(of: "^[a-zA-Z0-9_.-]+$", options: .regularExpression) != nil, ![".",".."].contains(parts[1]) else { return [] }
    return parts
}

private func contentsReadLabel(_ model: NativePanelModel) -> String {
    model.t("Preview workflows and verify commits on other branches (Contents read)",
            "允许预览工作流并核实非默认分支的提交（Contents 只读）")
}

private func tokenURL(_ repository: [String], write: Bool, workflowRead: Bool, variables: Bool = false, smart: Bool = false) -> String {
    guard repository.count == 2 else { return "" }
    var components = URLComponents(string: "https://github.com/settings/personal-access-tokens/new")
    var items = [URLQueryItem(name:"name",value:String(("SpareMill - "+repository[1]).prefix(40))),
                 URLQueryItem(name:"target_name",value:repository[0]),
                 URLQueryItem(name:"administration",value:"write"),
                 URLQueryItem(name:"actions",value:write ? "write" : "read")]
    if variables { items.append(.init(name: "actions_variables", value: "write")) }
    if smart { items.append(.init(name: "statuses", value: "write")) }
    if workflowRead || smart { items.append(.init(name: "contents", value: "read")) }
    components?.queryItems = items
    return components?.url?.absoluteString ?? ""
}

// MARK: - GitHub Connections

private struct GitHubConnection: Identifiable {
    let id: String
    let owner: String
    let app: Bool
    let slug: String
    let repositories: [String]
    let keyStorage: String
    let status: String
    let error: String
    let paused: Bool
    let draining: Bool

    init(_ row: Record) {
        id = row.value("id")
        owner = row.value("owner")
        app = row.value("auth_mode") == "app"
        slug = row.value("app_slug")
        repositories = row["repositories"] as? [String] ?? []
        keyStorage = row.value("key_storage")
        status = row.value("status")
        error = row.value("error")
        paused = row.flag("paused")
        draining = row.flag("draining")
    }

    var name: String {
        app ? owner + " · " + slug : (repositories.first ?? owner) + " · PAT"
    }
}

private extension NativePanelModel {
    var githubConnections: [GitHubConnection] { status.rows("github_connections").map(GitHubConnection.init) }
    var githubApps: [GitHubConnection] { githubConnections.filter { $0.app && !$0.paused && !$0.draining } }
    var githubSetup: Record { status["github_setup"] as? Record ?? [:] }
    var keychainAvailable: Bool { status.flag("keychain_available") }

    func hasActiveJobs(_ account: GitHubConnection) -> Bool {
        connections.contains { $0.record.value("github_id") == account.id && $0.busy }
    }

    func canReplaceKey(_ account: GitHubConnection) -> Bool {
        // A finished job may still need a working key to unregister its runner.
        keychainAvailable && !hasActiveJobs(account) && githubConnections.contains { $0.id == account.id && $0.app }
    }

    func canMoveKey(_ account: GitHubConnection) -> Bool {
        account.app && account.keyStorage == "file" && keychainAvailable && !account.draining
    }
}

private struct CoordinatorGitHub: View {
    @ObservedObject var model: NativePanelModel
    @State private var addingApp = false
    @State private var importingApp = false
    @State private var addingToken = false
    @State private var addingRepositories: GitHubConnection?
    @State private var discarding = false
    private var stage: String { model.githubSetup.value("stage") }
    private var repository: String { model.githubSetup.value("repository") }
    private var pending: Bool { !stage.isEmpty && stage != "connected" }
    private var setupName: String {
        let owner = model.githubSetup.value("owner")
        if !repository.isEmpty { return repository }
        if !owner.isEmpty { return owner }
        if model.githubSetup.value("account_type") == "organization" { return model.githubSetup.value("organization") }
        return model.t("Personal account", "个人账号")
    }
    private var installedApp: GitHubConnection? {
        guard stage == "connected" else { return nil }
        let id = model.githubSetup.value("connection_id")
        return model.githubApps.first { $0.id == id && $0.repositories.isEmpty }
    }
    private var pickerID: String? {
        guard !model.busy, !addingApp, !importingApp, !addingToken, addingRepositories == nil, !discarding else { return nil }
        return installedApp?.id
    }

    var body: some View {
        Form {
            if pending {
                Section(model.t("GitHub App setup", "设置 GitHub App")) { setup }
            } else {
                Section {
                    if !model.githubSetup.value("error").isEmpty {
                        Text(model.githubSetup.value("error")).foregroundStyle(.orange).textSelection(.enabled)
                    }
                    Text(model.t("Choose private repositories on GitHub, then decide which ones to enable here and which devices can run their jobs.",
                                 "先在 GitHub 授权私有仓库，再回到这里选择要启用的仓库和可接单的设备。"))
                        .foregroundStyle(.secondary)
                    Button { model.errorMessage = ""; addingApp = true } label: {
                        Label(model.t("Connect with GitHub", "连接 GitHub"), systemImage: "link")
                    }.buttonStyle(.borderedProminent).controlSize(.large)
                        .disabled(model.busy || !model.keychainAvailable)
                    if !model.keychainAvailable {
                        Label(model.t("Keychain storage is unavailable. Use a Coordinator with Keychain support or add a token below.",
                                      "钥匙串不可用，请使用支持钥匙串的管理端，或在下方添加令牌。"), systemImage: "lock.trianglebadge.exclamationmark")
                            .foregroundStyle(.orange)
                    }
                    Button(model.t("Connect Existing GitHub App…", "连接已有 GitHub App…")) {
                        model.errorMessage = ""
                        importingApp = true
                    }.disabled(model.busy || !model.keychainAvailable)
                    Text(model.t("Already have an App ID and PEM key? Import the installation without signing in.",
                                 "已有 App ID 和 PEM 私钥？可直接导入，无需登录 GitHub。"))
                        .font(.callout).foregroundStyle(.secondary)
                    Button(model.t("Add Personal Access Token…", "添加个人访问令牌…")) {
                        model.errorMessage = ""
                        addingToken = true
                    }.disabled(model.busy)
                }
            }
            if !model.githubConnections.isEmpty {
                Section(model.t("Connections", "连接")) {
                    if installedApp != nil || model.lastCommand == "github-import" {
                        Label(model.t("App connected. Choose Add Repositories next to the App to enable jobs.",
                                      "应用已连接。点击对应应用旁的「添加仓库」来启用任务。"), systemImage: "checkmark.circle")
                    }
                    ForEach(model.githubConnections) { connection in
                        GitHubConnectionRow(model: model, connection: connection) {
                            model.errorMessage = ""
                            addingRepositories = connection
                        }
                    }
                }
            }
        }.formStyle(.grouped)
        .sheet(isPresented: $addingApp) { GitHubAppSheet(model: model) }
        .sheet(isPresented: $importingApp) { GitHubKeySheet(model: model) }
        .sheet(isPresented: $addingToken) { AddRepositorySheet(model: model) }
        .sheet(item: $addingRepositories) { app in AddRepositorySheet(model: model, appID: app.id) }
        .onChange(of: pickerID, initial: true) { _, id in
            guard let id, id != model.offeredGitHubConnectionID else { return }
            model.offeredGitHubConnectionID = id
            addingRepositories = installedApp
        }
        .onChange(of: model.resultRevision) { _, _ in
            if model.lastCommand == "connection-add" { model.navigate(.repository) }
        }
    }

    private func resume() {
        if !repository.isEmpty {
            model.perform("github-connect", ["repository": repository])
        } else {
            model.perform("github-connect", ["account_type": model.githubSetup.value("account_type"),
                                             "organization": model.githubSetup.value("organization")])
        }
    }

    @ViewBuilder private var setup: some View {
        if !model.githubSetup.value("error").isEmpty {
            Text(model.githubSetup.value("error")).foregroundStyle(.orange).textSelection(.enabled)
        }
        Label(setupName, systemImage: "lock").fontWeight(.medium)
        if stage == "exchanging" {
            ProgressView(model.t("Saving the key locally…", "正在本机保存私钥…"))
        } else {
            if stage == "creating" {
                Text(model.t("Confirm creation in your browser. Leave Coordinator running while you install the App.",
                             "请在浏览器中确认创建，并在安装应用期间保持管理端运行。"))
            } else if repository.isEmpty {
                Text(model.t("On GitHub, choose “Only select repositories”, select your private repositories and click Install. The list will open here after verification.",
                             "在 GitHub 选择「Only select repositories」，勾选私有仓库并点击「Install」。验证完成后，这里会自动打开仓库列表。"))
            } else {
                Text(model.t("On GitHub choose “Only select repositories” and include \(repository). Then return here to add repositories.",
                             "在 GitHub 选择「Only select repositories」并勾选 \(repository)。完成后，回到这里添加仓库。"))
            }
            HStack {
                if stage != "paused" { ProgressView().controlSize(.small) }
                if stage != "creating" {
                    Button(model.t("Continue Installation…", "继续安装…"), action: resume)
                }
                Button(model.t("Cancel Setup…", "取消设置…"), role: .destructive) { discarding = true }
            }
            .disabled(model.busy)
            .confirmationDialog(model.t("Cancel GitHub App setup?", "取消 GitHub App 设置？"),
                                isPresented: $discarding, titleVisibility: .visible) {
                Button(model.t("Cancel Setup", "取消设置"), role: .destructive) { model.perform("github-cancel") }
                Button(model.t("Keep Setting Up", "继续设置"), role: .cancel) {}
            } message: {
                Text(model.t("Pending setup on this Mac will be discarded. Any App already created on GitHub will stay there.",
                             "将放弃此 Mac 上未完成的设置。在 GitHub 上已创建的应用会保留。"))
            }
        }
    }
}

private struct GitHubAppSheet: View {
    @State private var variables = false
    @State private var smartPermissions = false
    @ObservedObject var model: NativePanelModel
    @Environment(\.dismiss) private var dismiss
    @State private var accountType = "personal"
    @State private var organization = ""
    @State private var preview = false
    private var org: String {
        let raw = organization.trimmingCharacters(in: .whitespacesAndNewlines)
        for prefix in ["https://github.com/", "github.com/"] where raw.lowercased().hasPrefix(prefix) {
            return String(raw.dropFirst(prefix.count)).trimmingCharacters(in: CharacterSet(charactersIn: "/"))
        }
        return raw
    }
    private var validOrganization: Bool {
        org.count <= 39 && org.range(of: "^[a-zA-Z0-9]+(-[a-zA-Z0-9]+)*$", options: .regularExpression) != nil
    }

    var body: some View {
        VStack(alignment: .leading, spacing: 14) {
            Text(model.t("Connect with GitHub", "连接 GitHub")).font(.title2.bold())
            ScrollView {
                VStack(alignment: .leading, spacing: 12) {
                    Text(model.t("Who owns the private repositories you want to use?", "要接入的私有仓库属于哪个账号？"))
                    Picker(model.t("Repository owner", "仓库所有者"), selection: $accountType) {
                        Text(model.t("Personal account", "个人账号")).tag("personal")
                        Text(model.t("Organization", "组织")).tag("organization")
                    }.pickerStyle(.segmented).labelsHidden()
                    if accountType == "organization" {
                        TextField(model.t("Organization name", "组织名称"), text: $organization, prompt: Text("my-team"))
                            .textFieldStyle(.roundedBorder)
                        Text(model.t("Enter my-team or paste https://github.com/my-team.", "填写组织名 my-team 或粘贴 https://github.com/my-team。"))
                            .font(.callout).foregroundStyle(.secondary)
                        if org.isEmpty {
                            Text(model.t("Enter a GitHub organization to continue.", "填写 GitHub 组织名称后即可继续。"))
                                .font(.callout).foregroundStyle(.secondary)
                        } else if !validOrganization {
                            Text(model.t("Use up to 39 letters or numbers, with single hyphens between them.",
                                         "请使用不超过 39 个英文字母或数字，中间可用单个短横线连接。"))
                                .font(.callout).foregroundStyle(.orange)
                        }
                    } else {
                        Text(model.t("GitHub will use the account signed in to your browser.", "GitHub 将使用浏览器中登录的个人账号。"))
                            .foregroundStyle(.secondary)
                    }
                    Divider()
                    Text(model.t("On GitHub, confirm creation of a private GitHub App and choose “Only select repositories”. Coordinator saves the private key in this Mac’s Keychain.",
                                 "在 GitHub 确认创建私有 GitHub App，选择「Only select repositories」并勾选仓库。管理端会将私钥保存在本机钥匙串。"))
                    Text(model.t("Administration read and write registers temporary runners. Actions read and write enables jobs, tests and retries.",
                                 "Administration 读写权限用于注册临时 Runner，Actions 读写权限用于接单、验收和重试。"))
                        .foregroundStyle(.secondary)
                    Toggle(contentsReadLabel(model), isOn: $preview)
                        .toggleStyle(.checkbox)
                    Toggle(model.t("Allow Smart Fallback later (Commit statuses read and write, Contents read)",
                                   "允许日后开启智能兜底（Commit statuses 读写，Contents 只读）"), isOn: $smartPermissions)
                        .toggleStyle(.checkbox)
                    Toggle(model.t("Allow variable-based fallback later (Variables read and write)",
                                   "允许日后开启仓库变量兜底（Variables 读写权限）"), isOn: $variables)
                        .toggleStyle(.checkbox)
                    if !model.errorMessage.isEmpty {
                        Text(model.errorMessage).textSelection(.enabled).foregroundStyle(.orange)
                    }
                }.frame(maxWidth: .infinity, alignment: .leading)
            }
            HStack {
                if model.busy { ProgressView().controlSize(.small) }
                Spacer()
                Button(model.t("Cancel", "取消")) { dismiss() }.keyboardShortcut(.cancelAction)
                Button(model.t("Continue to GitHub", "前往 GitHub")) {
                    model.perform("github-connect", ["account_type": accountType,
                                                     "organization": accountType == "organization" ? org : "",
                                                     "variables_write": String(variables),
                                                     "smart_fallback_permissions": String(smartPermissions),
                                                     "workflow_read": String(preview)])
                }.keyboardShortcut(.defaultAction)
                    .disabled((accountType == "organization" && !validOrganization) || !model.keychainAvailable)
            }
        }
        .disabled(model.busy)
        .padding(24).frame(width: 520, height: 480)
        .interactiveDismissDisabled(model.busy)
        .onChange(of: model.resultRevision) { _, _ in
            if model.lastCommand == "github-connect" { dismiss() }
        }
    }
}

// Keep PEM bytes out of published SwiftUI state, model snapshots and preferences.
// Select once so that inspection and import always use the same private key.
private final class SelectedPEM: ObservableObject {
    enum Selection { case empty, invalid, ready }
    @Published private(set) var selection: Selection = .empty
    private var bytes = Data()
    private static let limit = 32 * 1024

    private static func read(_ url: URL) -> Data? {
        guard url.isFileURL, url.pathExtension.lowercased() == "pem" else { return nil }
        let scoped = url.startAccessingSecurityScopedResource()
        defer { if scoped { url.stopAccessingSecurityScopedResource() } }
        let fd = Darwin.open(url.path, O_RDONLY | O_CLOEXEC | O_NOFOLLOW | O_NONBLOCK)
        guard fd >= 0 else { return nil }
        let file = FileHandle(fileDescriptor: fd, closeOnDealloc: true)
        defer { try? file.close() }
        var info = stat()
        guard fstat(fd, &info) == 0, info.st_mode & S_IFMT == S_IFREG,
              info.st_size > 0, info.st_size <= limit,
              let data = try? file.read(upToCount: limit + 1), data.count == info.st_size,
              let pem = String(data: data, encoding: .utf8)?.trimmingCharacters(in: .whitespacesAndNewlines),
              !pem.contains("\0"), ["RSA PRIVATE KEY", "PRIVATE KEY"].contains(where: {
                  pem.hasPrefix("-----BEGIN \($0)-----") && pem.hasSuffix("-----END \($0)-----")
              }) else { return nil }
        return data
    }

    func select(_ url: URL) {
        clear()
        guard let data = Self.read(url) else { selection = .invalid; return }
        bytes = data
        selection = .ready
    }

    func send(_ command: String, fields: [String: String], to model: NativePanelModel) {
        guard ["github-inspect", "github-import", "github-replace-key"].contains(command),
              selection == .ready, !bytes.isEmpty, !model.busy, model.keychainAvailable else { return }
        var fields = fields
        fields["pem"] = String(decoding: bytes, as: UTF8.self)
        model.perform(command, fields)
    }

    func clear() {
        bytes.resetBytes(in: bytes.startIndex..<bytes.endIndex)
        bytes = Data()
        selection = .empty
    }
}

private struct GitHubAppInspection {
    struct Installation: Identifiable {
        let id: String
        let owner: String
        let suspended: Bool

        init?(_ row: Record) {
            id = row.value("id")
            owner = row.value("owner")
            suspended = row.flag("suspended")
            guard let number = Int64(id), number > 0, !owner.isEmpty else { return nil }
        }
    }

    let id: String
    let slug: String
    let installations: [Installation]

    init?(_ record: Record) {
        id = record.value("app_id")
        slug = record.value("app_slug")
        installations = record.rows("installations").compactMap(Installation.init)
        guard let number = Int64(id), number > 0,
              slug.range(of: "^[a-zA-Z0-9][a-zA-Z0-9-]{0,99}$", options: .regularExpression) != nil else { return nil }
    }

    var defaultSelection: String {
        guard installations.count == 1, let only = installations.first, !only.suspended else { return "" }
        return only.id
    }

    func selectable(_ id: String) -> Bool {
        installations.contains { $0.id == id && !$0.suspended }
    }
}

private func isGitHubAppIdentifier(_ value: String) -> Bool {
    if let number = Int64(value) { return number > 0 && String(number) == value }
    // Older GitHub App Client IDs include a dot after the Iv1 prefix.
    return value.range(of: "^[A-Za-z][A-Za-z0-9._-]{1,99}$", options: .regularExpression) != nil
}

private struct GitHubKeySheet: View {
    @ObservedObject var model: NativePanelModel
    var connection: GitHubConnection? = nil
    var didReplace: () -> Void = {}
    @Environment(\.dismiss) private var dismiss
    @StateObject private var key = SelectedPEM()
    @State private var identifier = ""
    @State private var inspected: GitHubAppInspection?
    @State private var installationID = ""
    private var trimmedID: String { identifier.trimmingCharacters(in: .whitespacesAndNewlines) }
    private var validID: Bool { isGitHubAppIdentifier(trimmedID) }
    private var canSubmit: Bool {
        guard key.selection == .ready, model.keychainAvailable else { return false }
        if let connection { return model.canReplaceKey(connection) }
        if let inspected { return validID && inspected.selectable(installationID) }
        return validID
    }

    var body: some View {
        VStack(alignment: .leading, spacing: 12) {
            Text(connection == nil ? model.t("Connect Existing GitHub App", "连接已有 GitHub App")
                                   : model.t("Replace Private Key", "更换私钥"))
                .font(.title2.bold())
            ScrollView {
                VStack(alignment: .leading, spacing: 12) {
                    if let connection {
                        Label(connection.name, systemImage: "link.circle.fill").fontWeight(.medium)
                        if connection.draining {
                            Label(model.t("The new key will let Coordinator finish pending cleanup. This connection will still disconnect.",
                                          "新私钥可让管理端完成待处理的清理工作。清理结束后仍会断开此连接。"), systemImage: "hourglass")
                        }
                        Text(model.t("Wait for this connection’s jobs to finish. This replaces only its local key. Verify the new key and check whether other connections still use the old one before revoking it separately on GitHub.",
                                     "请等待此连接的所有任务结束。仅更换此连接的本地私钥。请先验证新私钥，检查其他连接是否仍依赖旧私钥，再单独前往 GitHub 撤销旧私钥。"))
                    } else {
                        Text(model.t("Use the App ID or Client ID from your GitHub App settings. Grant access to a private repository with Actions and Administration read and write. Add Contents read access to preview workflows and verify commits on other branches.",
                                     "填写 GitHub App 设置中的 App ID 或 Client ID。请至少选择一个私有仓库，并授予 Actions 和 Administration 读写权限。预览工作流和核实非默认分支的提交还需要 Contents 只读权限。"))
                        LabeledContent("App ID / Client ID") {
                            TextField(model.t("App ID or Client ID", "App ID 或 Client ID"), text: $identifier)
                                .textFieldStyle(.roundedBorder)
                                .onChange(of: identifier) { _, _ in resetInspection() }
                        }
                        if !trimmedID.isEmpty && !validID {
                            Text(model.t("Use a numeric App ID or a Client ID starting with a letter.",
                                         "请填写数字 App ID 或以字母开头的 Client ID。")).foregroundStyle(.orange)
                        }
                    }
                    HStack {
                        Button(key.selection == .ready ? model.t("Choose Another PEM…", "重新选择 PEM…")
                                                       : model.t("Choose PEM File…", "选择 PEM 文件…")) { chooseKey() }
                        if key.selection == .ready {
                            Label(model.t("Private key selected", "已选择私钥"), systemImage: "checkmark.circle")
                        } else {
                            Text(model.t("UTF-8 PEM, up to 32 KiB", "UTF-8 编码的 PEM 文件，最大 32 KiB"))
                        }
                    }.foregroundStyle(.secondary)
                    if key.selection == .invalid {
                        Text(model.t("Choose a readable GitHub App private key in a .pem file up to 32 KiB.",
                                     "请选择可读取的 GitHub App 私钥文件，扩展名为 .pem，大小不超过 32 KiB。")).foregroundStyle(.orange)
                    }
                    if let inspected { installationPicker(inspected) }
                    Divider()
                    Label {
                        Text(model.t("This private key can authorize every installation of the App. Only use a Coordinator you trust.",
                                     "此私钥可为该应用的所有安装实例授权。请仅在可信的管理端使用。"))
                    } icon: { Image(systemName: "exclamationmark.shield").foregroundStyle(.orange) }
                    Text(connection == nil
                         ? model.t("Checking installations does not save the key. Connecting stores it in this Mac’s Keychain. You’ll choose repositories separately.",
                                   "检查安装实例时不会保存私钥。连接后，私钥将存入本机钥匙串，仓库需另行选择。")
                         : model.t("Coordinator stores the replacement key in this Mac’s Keychain.",
                                   "管理端会将新私钥存入本机钥匙串。"))
                        .font(.callout).foregroundStyle(.secondary)
                    if let connection, model.hasActiveJobs(connection) {
                        Text(model.t("Wait for running jobs to finish before replacing this key.",
                                     "请等正在运行的任务完成后再更换私钥。")).foregroundStyle(.orange)
                    }
                    if !model.errorMessage.isEmpty {
                        Text(model.errorMessage).foregroundStyle(.orange)
                    }
                }.frame(maxWidth: .infinity, alignment: .leading)
            }
            HStack {
                if model.busy { ProgressView().controlSize(.small) }
                Spacer()
                Button(model.t("Cancel", "取消")) { key.clear(); dismiss() }.keyboardShortcut(.cancelAction)
                Button(actionTitle) { submit() }
                    .keyboardShortcut(.defaultAction).disabled(!canSubmit)
            }
        }
        .disabled(model.busy)
        .padding(24).frame(width: 540, height: 490)
        .interactiveDismissDisabled(model.busy)
        .onChange(of: model.disconnected) { _, offline in
            if offline { key.clear(); dismiss() }
        }
        .onChange(of: model.resultRevision) { _, _ in
            switch model.lastCommand {
            case "github-inspect":
                let app = GitHubAppInspection(model.result)
                inspected = app
                installationID = app?.defaultSelection ?? ""
                if app == nil {
                    model.errorMessage = model.t("Could not confirm this App. Check the ID and private key.",
                                                 "无法确认此应用，请检查 ID 和私钥。")
                }
            case "github-import", "github-replace-key":
                key.clear()
                if model.lastCommand == "github-replace-key" { didReplace() }
                dismiss()
            default: break
            }
        }
        .onDisappear {
            key.clear()
            if model.lastCommand == "github-inspect" { model.result = [:] }
        }
    }

    @ViewBuilder private func installationPicker(_ app: GitHubAppInspection) -> some View {
        Divider()
        HStack {
            Text(app.slug).fontWeight(.medium)
            Text("App ID " + app.id).foregroundStyle(.secondary)
            Spacer()
            Button(model.t("Check Again", "重新检查")) { inspect() }
        }
        if app.installations.isEmpty {
            Text(model.t("No installations found. Install the App on GitHub, then check again.",
                         "未找到安装实例。请先在 GitHub 安装应用，再重新检查。"))
        } else {
            Picker(model.t("Installation", "安装实例"), selection: $installationID) {
                Text(model.t("Choose an account…", "选择账号…")).tag("")
                ForEach(app.installations) { item in
                    let suffix = item.suspended ? model.t(" (suspended)", "（已停用）") : ""
                    Text(item.owner + " · " + item.id + suffix).tag(item.id).disabled(item.suspended)
                }
            }
        }
        GitHubLink(title: model.t("Install or manage this App on GitHub", "在 GitHub 安装或管理此应用"),
                   destination: "https://github.com/apps/" + app.slug + "/installations/new")
    }

    private var actionTitle: String {
        if connection != nil { return model.t("Replace Key", "更换私钥") }
        return inspected == nil ? model.t("Check Installations", "检查安装实例") : model.t("Connect", "连接")
    }

    private func chooseKey() {
        let panel = NSOpenPanel()
        panel.title = model.t("Choose GitHub App private key", "选择 GitHub App 私钥")
        panel.canChooseFiles = true
        panel.canChooseDirectories = false
        panel.allowsMultipleSelection = false
        panel.resolvesAliases = false
        panel.allowsOtherFileTypes = false
        guard let type = UTType(filenameExtension: "pem") else { return }
        panel.allowedContentTypes = [type]
        guard panel.runModal() == .OK, let url = panel.url else { return }
        resetInspection()
        key.select(url)
    }

    private func resetInspection() {
        model.errorMessage = ""
        inspected = nil
        installationID = ""
    }

    private func inspect() {
        resetInspection()
        key.send("github-inspect", fields: ["identifier":trimmedID], to: model)
    }

    private func submit() {
        guard canSubmit else { return }
        if let connection {
            key.send("github-replace-key", fields: ["id":connection.id], to: model)
        } else if inspected != nil {
            key.send("github-import", fields: ["identifier":trimmedID, "installation_id":installationID], to: model)
        } else {
            inspect()
        }
    }
}

private struct GitHubConnectionRow: View {
    @ObservedObject var model: NativePanelModel
    let connection: GitHubConnection
    let add: () -> Void
    @State private var confirming = false
    @State private var verifying = false
    @State private var openingRepository = false
    @State private var verifiedAt: Date?
    @State private var replacingKey = false
    @State private var securingKey = false
    @State private var keyChanged = false
    private var replaceKeyButton: some View {
        Button(model.t("Replace Private Key…", "更换私钥…")) {
            model.errorMessage = ""
            keyChanged = false
            replacingKey = true
        }.disabled(!model.keychainAvailable || (connection.draining && model.hasActiveJobs(connection)))
    }

    private var state: String {
        if connection.draining { return model.t("Disconnecting after cleanup", "回收后断开") }
        if connection.paused { return model.t("Paused", "已暂停") }
        switch connection.status {
        case "connected": return model.t("Connected", "已连接")
        case "error": return model.t("Needs attention", "需要检查")
        default: return model.t("Not verified this session", "本次启动后尚未验证")
        }
    }

    var body: some View {
        VStack(alignment: .leading, spacing: 7) {
            HStack {
                Label(connection.name, systemImage: connection.app ? "link.circle.fill" : "key.fill")
                    .fontWeight(.medium).textSelection(.enabled).lineLimit(2).truncationMode(.middle)
                Spacer()
                if connection.draining {
                    Button(model.t("Cancel Disconnect", "取消断开")) { perform("pause") }
                        .help(model.t("Keep the connection paused after cleanup.", "保留连接并保持暂停。"))
                } else {
                    if verifying && model.busy { ProgressView().controlSize(.small) }
                    Button(model.t("Verify Connection", "验证连接")) {
                        verifying = true
                        perform("verify")
                    }
                    Button(connection.paused ? model.t("Resume", "恢复") : model.t("Pause", "暂停")) {
                        perform(connection.paused ? "resume" : "pause")
                    }
                    Menu {
                        if connection.app {
                            Button(model.t("Manage Access on GitHub…", "在 GitHub 管理授权…")) { perform("reauthorize") }
                            replaceKeyButton
                            if model.canMoveKey(connection) {
                                Button(model.t("Move to Keychain…", "移至钥匙串…")) { securingKey = true }
                                    .disabled(model.hasActiveJobs(connection))
                            }
                            Divider()
                        }
                        Button(model.t("Disconnect…", "断开连接…"), role: .destructive) { confirming = true }
                    } label: { Image(systemName: "ellipsis.circle") }
                    .menuStyle(.borderlessButton).fixedSize()
                    .accessibilityLabel(model.t("Connection actions for ", "连接操作 ") + connection.name)
                }
            }
            HStack {
                let count = connection.repositories.count
                Text(state + " · " + model.repositoryCount(count)).foregroundStyle(.secondary)
                Spacer()
                if connection.app && connection.draining {
                    replaceKeyButton
                        .help(model.t("Replace a revoked key so pending cleanup can finish.", "更换已撤销的私钥，让管理端完成清理。"))
                } else if connection.app {
                    Button(model.t("Add Repositories…", "添加仓库…"), action: add)
                        .disabled(connection.paused || connection.draining)
                } else if let repo = model.connections.first(where: { $0.record.value("github_id") == connection.id }) {
                    Button(model.t("Repository Settings…", "仓库设置…")) {
                        if repo.selected {
                            model.navigate(.repository)
                        } else {
                            openingRepository = true
                            model.connectionAction("switch", repo)
                        }
                    }.disabled(connection.draining)
                }
            }
            if connection.app && !connection.repositories.isEmpty {
                Text(connection.repositories.joined(separator: ", ")).font(.callout).foregroundStyle(.secondary).textSelection(.enabled)
            }
            if connection.app {
                HStack {
                    if connection.keyStorage == "keychain" {
                        Label(model.t("Private key in Keychain", "私钥存于钥匙串"), systemImage: "lock.fill")
                    } else if connection.keyStorage == "file" {
                        Label(model.t("Private key in a local file", "私钥存于本机文件"), systemImage: "doc")
                        if model.canMoveKey(connection) {
                            Button(model.t("Move to Keychain…", "移至钥匙串…")) { securingKey = true }
                                .buttonStyle(.link).foregroundStyle(.tint)
                                .disabled(model.hasActiveJobs(connection))
                                .help(model.t("Wait for running jobs and cleanup to finish before moving the key.",
                                              "请等任务和清理工作完成后再移动私钥。"))
                        }
                    }
                    if keyChanged {
                        Label(model.t("Key replaced", "已更换私钥"), systemImage: "checkmark.circle")
                    }
                }.font(.callout).foregroundStyle(.secondary)
            }
            if !connection.error.isEmpty {
                Text(connection.error == "GitHub verification failed" ? model.t("GitHub verification failed", "GitHub 验证失败") : connection.error)
                    .foregroundStyle(.orange).textSelection(.enabled)
            } else if let verifiedAt {
                Label(model.t("Verified at ", "验证通过于 ") + verifiedAt.formatted(date: .omitted, time: .standard),
                      systemImage: "checkmark.circle").font(.caption).foregroundStyle(.secondary)
            }
        }
        .padding(.vertical, 5)
        .disabled(model.busy)
        .sheet(isPresented: $replacingKey) {
            GitHubKeySheet(model: model, connection: connection) {
                keyChanged = true
                verifiedAt = nil
            }
        }
        .confirmationDialog(model.t("Move this key to Keychain?", "将此私钥移至钥匙串？"),
                            isPresented: $securingKey, titleVisibility: .visible) {
            Button(model.t("Move to Keychain", "移至钥匙串")) {
                if model.canMoveKey(connection) && !model.hasActiveJobs(connection) {
                    verifiedAt = nil
                    model.perform("github-secure-key", ["id":connection.id])
                }
            }
            Button(model.t("Cancel", "取消"), role: .cancel) {}
        } message: {
            Text(connection.name + "\n" + model.t("Coordinator will move this connection’s local key into this Mac’s Keychain. The App and its permissions on GitHub stay the same.",
                                               "管理端会将此连接的本地私钥移至本机钥匙串。GitHub 上的应用及授权范围保持不变。"))
        }
        .confirmationDialog(model.t("Disconnect ", "断开连接 ") + connection.name + model.t("?", "？"),
                            isPresented: $confirming, titleVisibility: .visible) {
            Button(model.t("Disconnect", "断开连接"), role: .destructive) { perform("disconnect") }
            Button(model.t("Cancel", "取消"), role: .cancel) {}
        } message: {
            Text(model.t("This will remove the connection and its linked repositories from Coordinator after running jobs finish. Device pairings and permissions on GitHub will stay in place.",
                         "运行中的任务完成后，管理端将移除此连接及其关联仓库。设备配对和 GitHub 上的授权会保留。")
                 + "\n" + connection.repositories.joined(separator: ", "))
        }
        .onChange(of: connection.repositories) { _, _ in confirming = false }
        .onChange(of: model.hasActiveJobs(connection)) { _, active in if active { securingKey = false } }
        .onChange(of: model.busy) { _, busy in
            guard !busy else { return }
            if verifying { verifiedAt = model.errorMessage.isEmpty ? Date() : nil }
            if openingRepository && model.errorMessage.isEmpty &&
               model.connections.contains(where: { $0.selected && $0.record.value("github_id") == connection.id }) {
                model.navigate(.repository)
            }
            verifying = false
            openingRepository = false
        }
    }

    private func perform(_ action: String) {
        model.perform("github-connection", ["id":connection.id, "action":action])
    }
}

// MARK: - Repositories

private struct RepositoryConnections: View {
    @ObservedObject var model: NativePanelModel
    @State private var adding: GitHubConnection?

    private func details(_ item: NativeConnection) -> String {
        let auth = item.record.value("auth_mode") == "app" ? "GitHub App · " + item.record.value("app_slug") : "PAT"
        let state = item.githubPaused ? model.t(" (paused)", "（已暂停）") : ""
        let details = auth + state + " · " + model.poolName(item.poolID)
        guard item.busy else { return details }
        return details + " · " + model.t("Active jobs ", "活动任务 ") + item.record.value("active_leases")
    }

    var body: some View {
        Section {
            ForEach(model.connections) { item in
                NativeConnectionRow(model: model, item: item, details: details(item))
            }
            if model.connections.isEmpty {
                EmptyLine(icon: "folder", text: model.t("No repositories yet", "尚未添加仓库"))
            }
            HStack {
                if let first = model.githubApps.first {
                    Button {
                        model.errorMessage = ""
                        let selected = model.connections.first { $0.selected }?.record.value("github_id")
                        adding = model.githubApps.first { $0.id == selected } ?? first
                    } label: {
                        Label(model.t("Add Repositories…", "添加仓库…"), systemImage: "plus")
                    }.buttonStyle(.borderedProminent).disabled(model.busy)
                }
                Button(model.t("GitHub Connections…", "GitHub 连接…")) { model.navigate(.github) }
            }
        } header: {
            Text(model.t("Connected repositories", "已连接仓库"))
        } footer: {
            if !model.connections.isEmpty {
                Text(model.t("Switch to see a repository’s queue, history and settings. Other repositories keep running.",
                             "切换后查看对应仓库的队列、任务记录和设置。其他仓库会继续运行。"))
            } else if model.githubApps.isEmpty {
                Text(model.t("Add or resume a GitHub connection to choose repositories.", "添加或恢复 GitHub 连接后，即可选择仓库。"))
            }
        }
        .sheet(item: $adding) { app in AddRepositorySheet(model: model, appID: app.id) }
    }
}

private struct AddRepositorySheet: View {
    @ObservedObject var model: NativePanelModel
    @Environment(\.dismiss) private var dismiss
    var appID: String? = nil
    private var useApp: Bool { appID != nil }
    @State private var selectedAppID: String?
    private var sourceID: String { selectedAppID ?? appID ?? "" }
    @State private var poolID = "none"
    @State private var repositories: [String] = []
    @State private var selected: Set<String> = []
    @State private var search = ""
    @State private var repo = ""
    @State private var token = ""
    @State private var workflowRead = false
    @State private var smartAccess = false
    @State private var loading = false
    private var sources: [GitHubConnection] { model.githubApps }
    private var source: GitHubConnection? { sources.first { $0.id == sourceID } }
    private var valid: Bool {
        if useApp { return source != nil && !selected.isEmpty && selected.isSubset(of: Set(repositories)) }
        return repositoryParts(repo).count == 2 && !token.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty
    }
    private var matches: [String] {
        let term = search.trimmingCharacters(in: .whitespacesAndNewlines)
        return term.isEmpty ? repositories : repositories.filter { $0.localizedCaseInsensitiveContains(term) }
    }

    var body: some View {
        VStack(alignment: .leading, spacing: 14) {
            Text(useApp ? model.t("Add private repositories", "添加私有仓库") : model.t("Add personal access token", "添加个人访问令牌"))
                .font(.title2.bold())
            Group {
                if useApp { appChoices }
                else { tokenForm }
                Picker(model.t("Runner Pool", "Runner 池"), selection: $poolID) {
                    Text(model.poolName("none")).tag("none")
                    ForEach(model.pools) { pool in Text(pool.name).tag(pool.id) }
                    Text(model.poolName("all")).tag("all")
                }
                Text(scope).font(.callout).foregroundStyle(.secondary).lineLimit(3).help(scope)
            }.disabled(model.busy)
            if !model.errorMessage.isEmpty {
                Label(model.errorMessage, systemImage: "exclamationmark.triangle")
                    .foregroundStyle(.orange).textSelection(.enabled)
            }
            Divider()
            HStack {
                if model.busy { ProgressView().controlSize(.small) }
                Spacer()
                Button(model.t("Cancel", "取消")) { dismiss() }
                    .keyboardShortcut(.cancelAction).disabled(model.busy)
                Button(useApp ? model.t("Connect (\(selected.count))", "连接（\(selected.count)）") : model.t("Verify and Connect", "验证并连接")) {
                    connect()
                }.keyboardShortcut(.defaultAction).disabled(model.busy || !valid)
            }
        }
        .padding(22).frame(width: 550, height: 500)
        .interactiveDismissDisabled(model.busy)
        .onAppear {
            if useApp { fetch(from: sourceID) }
        }
        .onChange(of: model.pools) { before, after in
            guard poolID != "none" && poolID != "all" else { return }
            if before.first(where: { $0.id == poolID }) != after.first(where: { $0.id == poolID }) {
                poolID = "none"
                model.errorMessage = model.t("Pool membership changed. Review the pool before connecting.",
                                             "设备池成员已变动，请重新确认设备池后再连接。")
            }
        }
        .onChange(of: sources.map(\.id)) { _, _ in
            if useApp && source == nil { dismiss() }
        }
        .onChange(of: model.resultRevision) { _, _ in
            if model.lastCommand == "connection-add" { token = ""; dismiss() }
            if model.lastCommand == "app-repositories" {
                repositories = (model.result["repositories"] as? [String] ?? []).sorted()
                selected.formIntersection(repositories)
                loading = false
            }
        }
    }

    @ViewBuilder private var appChoices: some View {
        HStack {
            Picker(model.t("GitHub Connection", "GitHub 连接"), selection: Binding(get: { sourceID }, set: {
                selectedAppID = $0
                poolID = "none"
                fetch(from: $0)
            })) {
                ForEach(sources) { item in Text(item.name).tag(item.id) }
            }
            Button { fetch(from: sourceID, reload: true) } label: { Image(systemName: "arrow.clockwise") }
                .accessibilityLabel(model.t("Reload repositories", "刷新仓库列表"))
        }
        if repositories.isEmpty {
            if model.busy {
                ProgressView(model.t("Loading private repositories…", "正在加载私有仓库…"))
                    .frame(maxWidth: .infinity, maxHeight: .infinity)
            } else if loading && !model.errorMessage.isEmpty {
                Button(model.t("Retry loading repositories", "重试加载仓库")) { fetch(from: sourceID, reload: true) }
                    .frame(maxWidth: .infinity, maxHeight: .infinity)
            } else {
                EmptyLine(icon: "folder", text: model.t("No additional private repositories available.", "暂无其他可添加的私有仓库。"))
                    .frame(maxWidth: .infinity, maxHeight: .infinity)
            }
        } else {
            HStack {
                TextField(model.t("Filter repositories", "筛选仓库"), text: $search)
                    .textFieldStyle(.roundedBorder)
                if !search.isEmpty { Button(model.t("Clear", "清空搜索")) { search = "" } }
                if !selected.isEmpty {
                    Button(model.t("Deselect all", "取消全选")) { selected.removeAll() }
                }
            }
            let hidden = selected.subtracting(matches).count
            if hidden > 0 {
                Text(model.t("\(hidden) selected outside the filter", "筛选结果外还有 \(hidden) 个已选仓库"))
                    .font(.caption).foregroundStyle(.orange)
            }
            List(matches, id: \.self) { name in
                Toggle(name, isOn: Binding(get: { selected.contains(name) }, set: { checked in
                    if checked { selected.insert(name) } else { selected.remove(name) }
                })).toggleStyle(.checkbox)
            }
            .listStyle(.bordered)
            .overlay { if matches.isEmpty { Text(model.t("No matches", "没有匹配的仓库")).foregroundStyle(.secondary) } }
        }
        if let slug = source?.slug, !slug.isEmpty {
            GitHubLink(title: model.t("Review App access on GitHub", "在 GitHub 查看应用授权"),
                       destination: "https://github.com/apps/" + slug + "/installations/new")
            Text(model.t("If a repository is missing, ask its owner to grant this App access and reload the list.",
                         "若列表中没有目标仓库，请联系仓库所有者为此应用授权，再刷新列表。"))
                .font(.callout).foregroundStyle(.secondary)
        }
    }

    private var scope: String {
        switch poolID {
        case "all":
            return model.t("Every paired device, including future devices, can receive these jobs.",
                           "所有已配对设备，包括将来配对的设备，都可以接收这些任务。")
        case "none":
            return model.t("Jobs will wait until you assign devices in Runner Pools.",
                           "任务会等待，直到你在「Runner 池」中指定设备。")
        default:
            guard let pool = model.pools.first(where: { $0.id == poolID }) else { return "" }
            return model.t("Pool members · ", "设备池成员 · ") + model.members(pool)
        }
    }

    private var tokenForm: some View {
        Form {
            Section(model.t("Private repository", "私有仓库")) {
                TextField(model.t("Repository", "仓库"), text: $repo, prompt: Text("owner/repository"))
                let owner = repositoryParts(repo)
                if owner.count != 2 {
                    Text(model.t("Enter owner/repository or paste its GitHub URL to create a token.",
                                 "请先填写 owner/repository 或粘贴 GitHub 仓库网址，再创建令牌。"))
                        .foregroundStyle(.secondary)
                } else if owner.joined(separator: "/") != repo {
                    Text(owner.joined(separator: "/")).foregroundStyle(.secondary)
                }
                SecureField(model.t("GitHub token", "GitHub 令牌"), text: $token, prompt: Text(model.t("Paste fine-grained token", "粘贴细粒度令牌")))
            }
            Section(model.t("Create a token for this repository", "为此仓库创建令牌")) {
                Text(model.t("Select only this repository. Allow Administration read and write for Runner registration, and Actions read and write for tests and retries.",
                             "仅选择此仓库。注册 Runner 需要 Administration 读写权限，验收和重试需要 Actions 读写权限。"))
                Toggle(contentsReadLabel(model), isOn: $workflowRead)
                Toggle(model.t("Allow Smart Fallback (Commit statuses read and write, Contents read)",
                               "允许智能兜底（Commit statuses 读写，Contents 只读）"), isOn: $smartAccess)
                GitHubLink(title: model.t("Create token on GitHub", "在 GitHub 创建令牌"),
                           destination: tokenURL(repositoryParts(repo), write: true, workflowRead: workflowRead, smart: smartAccess))
                GitHubLink(title: model.t("Create token for jobs only", "创建仅用于接单的令牌"),
                           destination: tokenURL(repositoryParts(repo), write: false, workflowRead: workflowRead, smart: smartAccess))
            }
        }.formStyle(.grouped)
    }

    private func fetch(from id: String, reload: Bool = false) {
        loading = true
        if !reload {
            selected.removeAll()
            search = ""
        }
        repositories.removeAll()
        if sources.contains(where: { $0.id == id }) { model.perform("app-repositories", ["id": id]) }
    }

    private func connect() {
        guard valid else { return }
        if useApp {
            model.perform("connection-add", ["auth_mode": "app", "id": sourceID, "pool_id":poolID,
                "repositories": selected.sorted().joined(separator: "\n")])
        } else {
            model.perform("connection-add", ["auth_mode": "pat", "repository": repositoryParts(repo).joined(separator: "/"), "token": token, "pool_id":poolID])
        }
    }
}

private struct CoordinatorRepository: View {
    @ObservedObject var model: NativePanelModel
    @State private var repo = ""
    @State private var token = ""
    @State private var cpus = 2
    @State private var memory = 3072
    @State private var arch = ""
    @State private var retry = false
    @State private var trustedBranches = false
    @State private var hosted = false
    @State private var smartFallback = false
    @State private var scheduling = RepositoryScheduling()
    @State private var docker = false
    @State private var workflowRead = false
    @State private var showGuide = false
    @State private var showWorkflows = false
    @State private var loaded = false
    @State private var verified = false
    @State private var baseline: [String:String] = [:]
    @State private var authMode = "pat"
    @State private var showPAT = false
    @State private var showCredentials = false
    @State private var preview = false
    private var usingApp: Bool { model.status.value("auth_mode") == "app" }
    private var hasApp: Bool { !model.status.value("app_slug").isEmpty }
    private var stage: String { model.status.value("app_setup") }
    private var setupActive: Bool { !stage.isEmpty && stage != "paused" }
    private var canResume: Bool { stage == "installing" || stage == "paused" }
    @ViewBuilder private var appConnection: some View {
        VStack(alignment: .leading, spacing: 9) {
            if !model.status.value("app_setup_error").isEmpty {
                Text(model.status.value("app_setup_error")).foregroundStyle(.orange).textSelection(.enabled)
            }
            if stage == "exchanging" {
                ProgressView(model.t("Saving the key locally…", "正在本机保存私钥…"))
            } else {
                if canResume {
                    Text(model.t("Choose Only select repositories. Include ", "在 GitHub 选 Only select repositories，勾选 ") + model.status.value("app_repository"))
                } else if stage == "creating" {
                    Text(model.t("Confirm creation on GitHub. Include this repository and any other private repositories you want to authorize.", "在 GitHub 确认创建，勾选此仓库及你希望授权的其他私库。"))
                } else {
                    Text(model.t("Create a private GitHub App under the repository owner. Coordinator saves the key in this Mac’s Keychain and switches this repository after verification. Add other repositories in GitHub Connections.", "在仓库所属账号下创建私有 GitHub App。管理端会将私钥保存到本机钥匙串，验证成功后为此仓库切换授权。其他仓库可在「GitHub 连接」中添加。"))
                    Text(model.t("Administration read and write registers temporary runners. Actions read and write enables jobs, tests and retries.", "Administration 读写权限用于注册临时 Runner，Actions 读写权限用于接单、验收和重试。")).font(.callout).foregroundStyle(.secondary)
                    Toggle(contentsReadLabel(model), isOn: $preview)
                }
                HStack {
                    if setupActive { ProgressView().controlSize(.small) }
                    if stage != "creating" {
                        Button(canResume ? model.t("Continue installation", "继续安装") : model.t("Connect with GitHub App", "连接 GitHub App")) {
                            token = ""
                            model.perform("app-connect", ["repository":repo, "workflow_read":String(preview)])
                        }.buttonStyle(.borderedProminent)
                        .disabled(model.busy || !loaded || repository.count != 2 || (!canResume && !model.keychainAvailable))
                    }
                    if setupActive {
                        Button(model.t("Stop waiting", "停止等待")) { model.perform("app-cancel") }.disabled(model.busy)
                    }
                }
            }
        }.padding(.vertical, 5)
    }
    private var configured: Bool { model.status.flag("configured") }
    private var repository: [String] { repositoryParts(repo) }
    private var current: NativeConnection? { model.connections.first { $0.selected } }
    private var draft: [String:String] {
        var fields = ["repository": repo, "cpus":String(cpus), "memory_mib":String(memory), "default_arch":arch,
                      "trusted_branches":String(trustedBranches), "auto_retry_runner_loss":String(retry),
                      "hosted_fallback":String(hosted), "smart_fallback":String(smartFallback), "docker":String(docker),
                      "auth_mode":authMode]
        // Keep the version that populated this draft, even if the next
        // refresh arrives while the user is editing. Older services omit it.
        scheduling.write(to: &fields)
        fields["revision"] = baseline["revision"]
        return fields
    }
    private var saved: [String:String] {
        let source = model.status
        var fields = ["repository":source.value("repository"), "cpus":source.value("cpus"), "memory_mib":source.value("memory_mib"),
                "default_arch":source.value("default_arch"), "trusted_branches":String(source.flag("trusted_branches")),
                "auto_retry_runner_loss":String(source.flag("auto_retry_runner_loss")),
                "hosted_fallback":String(source.flag("hosted_fallback")), "smart_fallback":String(source.flag("smart_fallback")),
                "docker":String(source.flag("docker")), "auth_mode":source.value("auth_mode") == "app" ? "app" : "pat"]
        RepositoryScheduling(source).write(to: &fields)
        fields["revision"] = source["configuration_revision"] as? String
        return fields
    }
    private var edited: Bool { loaded && configured && (draft != baseline || !token.isEmpty) }

    private var saveIssue: String? {
        if edited && saved != baseline {
            return model.t("Settings changed elsewhere. Reload before editing.", "设置已在其他地方修改，请重新载入。")
        }
        if current?.draining == true { return model.t("Disconnecting after cleanup", "回收后断开") }
        if current?.busy == true { return model.t("Save after active jobs and cleanup finish.", "请等当前任务及清理完成后再保存。") }
        if setupActive { return model.t("Finish GitHub setup first.", "请先完成 GitHub 设置。") }
        if repository.count != 2 { return model.t("Enter owner/repository or a GitHub URL.", "请输入 owner/repository 或 GitHub 网址。") }
        if authMode == "pat" && !model.status.flag("has_pat") && token.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty {
            return model.t("Enter a token under Change authentication.", "请在「更改认证方式」中填写令牌。")
        }
        if !(1...256).contains(cpus) || !(1024...1048576).contains(memory) {
            return model.t("Use 1–256 CPUs and 1,024–1,048,576 MiB.", "CPU 范围为 1–256，内存范围为 1,024–1,048,576 MiB。")
        }
        if !scheduling.valid(for: cpus) {
            return model.t("Choose a minimum at or below the default vCPU count.", "请选择不高于默认 vCPU 数的下限。")
        }
        if hosted && (arch.isEmpty || cpus > 2 || memory > 8192) {
            return model.t("Variable fallback needs an architecture and at most 2 CPUs and 8 GiB.",
                           "仓库变量兜底需选择架构，规格最多为 2 核、8 GiB。")
        }
        return nil
    }

    private var saveBar: some View {
        HStack(spacing: 10) {
            if model.busy { ProgressView().controlSize(.small) }
            VStack(alignment: .leading, spacing: 2) {
                if edited {
                    Text(model.t("Unsaved changes", "有未保存的更改")).fontWeight(.medium)
                } else if verified && saveIssue == nil {
                    Label(model.t("Verified and saved", "已验证并保存"), systemImage: "checkmark.circle").foregroundStyle(.green)
                }
                if let issue = saveIssue {
                    Text(issue).font(.callout).foregroundStyle(.secondary).fixedSize(horizontal: false, vertical: true)
                } else if edited {
                    Text(model.t("Save or revert before switching repositories.", "切换仓库前请保存或还原。")).font(.caption).foregroundStyle(.secondary)
                }
            }
            Spacer(minLength: 0)
            if edited {
                Button(saved != baseline ? model.t("Reload", "重新载入") : model.t("Revert", "还原")) {
                    token = ""; verified = false; model.errorMessage = ""; loadConfiguration()
                }.disabled(model.busy)
            }
            Button(model.t("Verify and Save", "验证并保存")) {
                var fields = draft
                if authMode == "pat", !token.isEmpty { fields["token"] = token }
                verified = false
                model.perform("configure", fields)
            }.buttonStyle(.borderedProminent).disabled(model.busy || !loaded || saveIssue != nil)
                .keyboardShortcut("s", modifiers: .command)
        }.padding(.horizontal).padding(.vertical, 10)
    }

    var body: some View {
        VStack(spacing: 0) {
            Form {
                RepositoryConnections(model: model).disabled(setupActive || edited)
                if let selected = current {
                    Section(model.t("Runner Pool", "Runner 池")) {
                        PoolAssignment(model: model, repository: selected)
                        if selected.poolID == "none" {
                            Text(model.t("Choose a pool to allow devices to receive jobs from this repository.", "请选择设备池，允许成员接收此仓库的任务。"))
                                .foregroundStyle(.secondary)
                        }
                        Button(model.t("Manage Runner Pools…", "管理 Runner 池…")) { model.navigate(.pools) }
                    }
                }
                if configured || !stage.isEmpty {
                    settings
                } else {
                    Section(model.t("First repository", "第一个仓库")) {
                        Toggle(model.t("Smart Scheduling", "智能调度"), isOn: Binding(
                            get: { model.status.flag("smart_scheduling") },
                            set: { model.perform("first-scheduling", ["enabled": String($0)]) }
                        ))
                        Text(model.t("Choose a device and VM size automatically for the first repository you connect. You can change this later in Job defaults.",
                                     "为第一个接入的仓库自动选择设备和虚拟机规格。连接后可在「任务默认设置」中更改。"))
                            .font(.callout).foregroundStyle(.secondary)
                    }
                }
            }.formStyle(.grouped).disabled(model.busy)
            if configured || !stage.isEmpty { Divider(); saveBar }
        }
        .onAppear { loadConfiguration() }
        .onDisappear { model.repositoryEdited = false; token = "" }
        .onChange(of: edited) { _, dirty in
            model.repositoryEdited = dirty
            if dirty { verified = false }
        }
        .onChange(of: saved) { _, _ in
            if !edited { verified = false; loadConfiguration() }
        }
        .onChange(of: authMode) { _, mode in showPAT = mode == "pat"; token = "" }
        .onChange(of: model.resultRevision) { _,_ in
            if model.lastCommand == "configure" {
                token = ""; loadConfiguration(model.result); verified = true
            }
        }
        .sheet(isPresented: $showWorkflows) { WorkflowSheet(model: model) }
    }

    @ViewBuilder private var settings: some View {
        Section(model.t("GitHub connection", "GitHub 连接")) {
            if configured {
                LabeledContent(model.t("Connected with", "当前连接方式"), value: usingApp ? "GitHub App · " + model.status.value("app_slug") : model.t("Personal access token (PAT)", "个人访问令牌（PAT）"))
            } else {
                TextField(model.t("Repository", "仓库"), text: $repo, prompt: Text("owner/repository")).disabled(setupActive)
            }
            if setupActive || canResume {
                credentials
            } else {
                DisclosureGroup(model.t("Change authentication…", "更改认证方式…"), isExpanded: $showCredentials) {
                    credentials
                }.onChange(of: showCredentials) { _, shown in
                    if !shown { token = ""; authMode = usingApp ? "app" : "pat" }
                }
            }
        }
        jobDefaults
    }

    @ViewBuilder private var credentials: some View {
        if hasApp {
            Picker(model.t("Authentication", "认证方式"), selection: $authMode) {
                Text("GitHub App").tag("app")
                Text(model.t("Personal access token (PAT)", "个人访问令牌（PAT）")).tag("pat")
            }.pickerStyle(.segmented)
        }
        if !hasApp || setupActive { appConnection }
        if authMode == "pat" {
            DisclosureGroup(model.t("Personal access token (PAT)", "个人访问令牌（PAT）"), isExpanded: $showPAT) {
                SecureField(model.t("GitHub token", "GitHub 令牌"), text: $token, prompt: Text(model.status.flag("has_pat") ? model.t("Leave blank to keep current token", "留空保留现有令牌") : model.t("Paste fine-grained token", "粘贴细粒度令牌")))
                DisclosureGroup(model.t("Create a personal access token", "创建个人访问令牌"), isExpanded: $showGuide) {
                    VStack(alignment: .leading, spacing: 8) {
                        Text(model.t("Choose the repository owner and grant access only to the selected repository.", "在 GitHub 选择仓库所有者，并且仅授权此仓库。"))
                        Text(model.t("Runner registration uses Administration read and write. Accepting jobs uses Actions read. Smoke tests and automatic retry also need Actions write.", "注册 Runner 需要 Administration 读写权限。接单需要 Actions 读取权限，运行验收和自动重试还需要 Actions 写入权限。")).foregroundStyle(.secondary)
                        Toggle(contentsReadLabel(model), isOn: $workflowRead)
                        if repository.count == 2 {
                            GitHubLink(title: model.t("Create token for jobs and smoke tests", "创建接单和验收令牌"), destination: tokenURL(repository, write: true, workflowRead: workflowRead, variables: hosted, smart: smartFallback))
                            if !retry { GitHubLink(title: model.t("Create token for jobs only", "创建仅用于接单的令牌"), destination: tokenURL(repository, write: false, workflowRead: workflowRead, variables: hosted, smart: smartFallback)) }
                        }
                    }.padding(.vertical, 5)
                }
            }
        } else {
            Text(model.t("Coordinator renews short-lived tokens for this repository automatically. Only a manual switch can use a saved PAT.", "管理端会自动续期此仓库的短期令牌。如需使用已保存的 PAT，请手动切换并保存。"))
                .foregroundStyle(.secondary)
        }
    }

    @ViewBuilder private var schedulingOptions: some View {
        Toggle(model.t("Smart Scheduling", "智能调度"), isOn: $scheduling.enabled)
        if scheduling.enabled {
            Text(model.t("Coordinator chooses a device based on the queue and available resources. Jobs without a size label can use extra CPU and memory. The memory setting above is their minimum.",
                         "管理端根据排队任务数和设备可用资源选择设备。未指定规格的任务可分到更多 CPU 和内存，内存不会低于上面的设定值。"))
                .font(.callout).foregroundStyle(.secondary)
        }
        if scheduling.enabled || !scheduling.valid(for: cpus) {
            Picker(model.t("Minimum vCPUs per VM", "每台虚拟机最低 vCPU 数"), selection: $scheduling.minimumCPUs) {
                Text(model.t("Use job default (\(cpus) vCPU)", "使用任务默认值（\(cpus) vCPU）")).tag(0)
                // Keep an edited floor visible until the admin resolves a smaller CPU default.
                if !scheduling.valid(for: cpus) {
                    Text("\(scheduling.minimumCPUs) vCPU").tag(scheduling.minimumCPUs).disabled(true)
                }
                ForEach(1...max(1, min(cpus, 256)), id: \.self) { count in
                    Text("\(count) vCPU").tag(count)
                }
            }
            Text(model.t("Lower the minimum only if your jobs can use fewer CPUs. More jobs can run locally at once, but each may take longer.",
                         "只有任务支持更少 CPU 时才建议降低下限。这样能让更多任务同时在本地运行，但单个任务可能更慢。"))
                .font(.callout).foregroundStyle(.secondary)
        }
    }

    @ViewBuilder private var jobDefaults: some View {
        Section(model.t("Branch policy", "分支策略")) {
            Toggle(model.t("Include trusted branches and pull requests from this repository", "允许本仓库的可信分支和 PR"), isOn: $trustedBranches)
            Text(model.t("When off, only pushes and manual runs on the default branch can request VMs. When on, people with write access can also run PRs from this repository into its default branch without extra permissions. Pushes and manual runs on other branches require Contents read access to verify the latest commit.",
                         "关闭时，仅默认分支的推送和手动运行可以申请 VM。开启后，有写权限的个人账号还可通过同仓 PR 申请 VM，目标必须是默认分支，无需额外授权。其他分支的推送和手动运行还需要 Contents 只读权限，以核实最新提交。"))
                .font(.callout).foregroundStyle(.secondary)
            Label(model.t("Code can run on paired devices before review. Enable this only if you trust everyone who can push. Keep SpareMill labels out of fork and pull_request_target jobs.",
                          "代码可能在审核前就在已配对设备上运行。请确认所有能推送代码的人都可信。请勿给 Fork 或 pull_request_target 任务使用 SpareMill 标签。"),
                  systemImage: "exclamationmark.triangle")
                .font(.callout).foregroundStyle(trustedBranches ? Color.orange : Color.secondary)
        }
        Section(model.t("Job defaults", "任务默认设置")) {
            Picker(model.t("Architecture", "架构"), selection: $arch) {
                if arch.isEmpty || model.status.value("default_arch").isEmpty {
                    Text(model.t("Recommend once and save", "推荐一次并保存")).tag("")
                }
                Text(model.t("Auto Architecture", "自动选择架构")).tag("auto")
                Text("ARM64").tag("arm64"); Text("x64").tag("x64")
            }
            if arch == "auto" {
                Text(model.t("Jobs can use any available ARM64 or x64 device in this pool that meets their requirements. Use sparemill-arm64 or sparemill-x64 to require one architecture.",
                             "任务可使用池内满足要求且有空闲资源的 ARM64 或 x64 设备。任务需要固定架构时，请使用 sparemill-arm64 或 sparemill-x64。"))
                    .font(.callout).foregroundStyle(.secondary).textSelection(.enabled)
            }
            HStack {
                Text(model.t("Default vCPUs", "默认 vCPU 数")); Spacer()
                TextField("vCPU", value: $cpus, format: .number.grouping(.never)).frame(width: 68)
                Stepper("vCPU", value: $cpus, in: 1...256).labelsHidden()
            }
            HStack {
                Text(model.t("Memory (MiB)", "内存 (MiB)")); Spacer()
                TextField("MiB", value: $memory, format: .number.grouping(.never)).frame(width: 82)
                Stepper("MiB", value: $memory, in: 1024...1048576, step: 256).labelsHidden()
                Menu(model.t("Presets", "常用规格")) {
                    ForEach([2, 3, 4, 8, 16, 32], id: \.self) { gib in
                        Button("\(gib) GiB") { memory = gib * 1024 }
                    }
                }.fixedSize()
            }
            schedulingOptions
            Toggle(model.t("Retry once on another device after a runner disconnects", "设备中途掉线时在其他设备重新运行一次"), isOn: $retry)
            Text(model.t("Use runs-on: sparemill for these defaults. A size label such as sparemill-4cpu-8gib always uses its exact size.", "普通任务使用 runs-on: sparemill。指定规格的标签（如 sparemill-4cpu-8gib）始终按指定规格运行。")).font(.callout).foregroundStyle(.secondary).textSelection(.enabled)
        }
        if configured {
            WorkflowOptions(model: model, hosted: $hosted, smart: $smartFallback, trustedBranches: trustedBranches, docker: $docker)
        }
        if configured {
            Section(model.t("Workflows", "工作流")) {
                Button(model.t("Review repository workflows…", "查看仓库工作流…")) {
                    model.errorMessage = ""
                    showWorkflows = true
                }
            }
        }
    }

    private func loadConfiguration(_ result: Record? = nil) {
        let data = result?["repository"] == nil ? model.status : (result ?? model.status)
        guard data["configured"] != nil else { return }
        authMode = data.value("auth_mode") == "app" ? "app" : "pat"
        repo = data.value("repository")
        if repo.isEmpty { repo = data.value("app_repository") }
        cpus = data["cpus"] as? Int ?? 2; memory = data["memory_mib"] as? Int ?? 3072
        arch = data.value("default_arch"); retry = data.flag("auto_retry_runner_loss")
        trustedBranches = data.flag("trusted_branches")
        hosted = data.flag("hosted_fallback")
        smartFallback = data.flag("smart_fallback")
        scheduling = RepositoryScheduling(data)
        docker = data.flag("docker")
        baseline = saved
        model.repositoryEdited = false
        loaded = true
    }
}

private struct WorkflowSheet: View {
    @ObservedObject var model: NativePanelModel
    @Environment(\.dismiss) private var dismiss
    @State private var catalog: Record = [:]
    @State private var review: Record = [:]
    @State private var selected: DataRow?
    @State private var source = ""
    @State private var page = 1
    @State private var requestedPage = 1
    @State private var usedPaste = false
    var initialFile: DataRow? = nil
    var body: some View {
        VStack(alignment: .leading, spacing: 12) {
            Text(model.t("Connect your workflows", "接入工作流")).font(.title2.bold())
            if !model.errorMessage.isEmpty {
                HStack {
                    Text(model.errorMessage).foregroundStyle(.red).textSelection(.enabled)
                    Spacer()
                    Button(model.t("Try Again", "重试")) {
                        if let file = selected { analyze(file, pasted: usedPaste) }
                        else { fetch(requestedPage) }
                    }.disabled(model.busy)
                }
            }
            if let file = selected {
                if model.status.flag("smart_fallback") {
                    Label(model.t("The labels below run locally only. To allow GitHub-hosted jobs, use the Smart Fallback example in Repositories.",
                                  "以下标签仅在本地运行。若需 GitHub 托管兜底，请使用「仓库」中的智能兜底示例。"),
                          systemImage: "info.circle").font(.callout).foregroundStyle(.secondary)
                }
                HStack {
                    Button {
                        model.errorMessage = ""
                        selected = nil; review = [:]; source = ""
                        if catalog.isEmpty { fetch(1) }
                    } label: { Label(model.t("Workflows", "工作流"), systemImage: "chevron.backward") }
                        .disabled(model.busy)
                    Text(file.record.value("name")).fontWeight(.medium)
                    Spacer()
                    GitHubLink(title: model.t("Edit on GitHub", "在 GitHub 编辑"), destination: review.value("edit_url"))
                }
                if !review.value("warning").isEmpty { Text(review.value("warning")).foregroundStyle(.secondary) }
                List(DataRow.make(review.rows("jobs"), key:"key")) { row in
                    VStack(alignment: .leading, spacing: 4) {
                        Text(row.record.value("name")).fontWeight(.medium)
                        if !row.record.value("current").isEmpty { Text(row.record.value("current")).font(.body.monospaced()) }
                        if !row.record.value("recommended").isEmpty {
                            HStack {
                                Text(row.record.value("recommended")).font(.body.monospaced())
                                Button(model.t("Copy", "复制")) { copyText(row.record.value("recommended")) }
                            }
                        }
                        if !row.record.value("reason").isEmpty { Text(row.record.value("reason")).foregroundStyle(.secondary) }
                    }.padding(.vertical, 3)
                }
                DisclosureGroup(model.t("Preview pasted YAML", "预览粘贴的 YAML")) {
                    TextEditor(text: $source).font(.body.monospaced()).frame(minHeight: 84)
                    Button(model.t("Analyze locally", "在本机分析")) {
                        analyze(file, pasted: true)
                    }.disabled(source.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty || model.busy)
                }
            } else {
                List(DataRow.make(catalog.rows("workflows"))) { row in
                    Button {
                        selected = row; source = ""; analyze(row)
                    } label: {
                        HStack {
                            VStack(alignment: .leading) { Text(row.record.value("name")); Text(row.record.value("path")).font(.caption).foregroundStyle(.secondary) }
                            Spacer(); Image(systemName:"chevron.forward").foregroundStyle(.tertiary)
                        }.contentShape(Rectangle())
                    }.buttonStyle(.plain).disabled(model.busy)
                }
                .overlay {
                    if !model.busy && model.errorMessage.isEmpty && catalog.rows("workflows").isEmpty {
                        EmptyLine(icon: "doc", text: model.t("No workflows found on this page.", "本页没有工作流。"))
                    }
                }
                HStack {
                    Button(model.t("Previous", "上一页")) { fetch(page-1) }.disabled(page <= 1 || model.busy)
                    Text(String(page)).foregroundStyle(.secondary)
                    Button(model.t("Next", "下一页")) { fetch(page+1) }.disabled(!catalog.flag("has_next") || model.busy)
                }
            }
            HStack {
                if model.busy { ProgressView().controlSize(.small) }
                Spacer(); Button(model.t("Done", "完成")) { dismiss() }.keyboardShortcut(.cancelAction)
            }
        }.padding(22).frame(width: 600, height: 480)
        .onAppear {
            if let file = initialFile { selected = file; analyze(file) }
            else { fetch(1) }
        }
        .onChange(of: model.resultRevision) { _,_ in
            if model.lastCommand == "workflow-catalog" { catalog = model.result; page = catalog["page"] as? Int ?? page }
            if model.lastCommand == "workflow-review" { review = model.result }
        }
    }
    private func fetch(_ next: Int) {
        requestedPage = next
        model.perform("workflow-catalog", ["page":String(next)])
    }

    private func analyze(_ file: DataRow, pasted: Bool = false) {
        review = [:]
        usedPaste = pasted
        var fields = ["id":file.id]
        if pasted { fields["source"] = source }
        model.perform("workflow-review", fields)
    }
}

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

    // Keep valid overrides for later. A disabled floor must not block a
    // smaller VM size or be sent to the service as an invalid setting.
    func followsDefaultOnSave(_ cpus: Int) -> Bool {
        !enabled && cpus > 0 && minimumCPUs > cpus
    }

    func write(to fields: inout [String: String]) {
        fields["smart_scheduling"] = String(enabled)
        let cpus = Int(fields["cpus"] ?? "") ?? 0
        fields["scheduling_min_cpus"] = String(followsDefaultOnSave(cpus) ? 0 : minimumCPUs)
    }

    func valid(for cpus: Int) -> Bool {
        minimumCPUs >= 0 && (minimumCPUs <= cpus || followsDefaultOnSave(cpus))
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

// Called once by the bridge, even if the user has left the Devices page.
func coordinatorCopyInvitation(_ response: [String: Any]) {
    guard let text = response["text"] as? String, !text.isEmpty else { return }
    copyText(text)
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

private struct SheetConnection: View {
    @ObservedObject var model: NativePanelModel
    var body: some View {
        if model.disconnected {
            HStack {
                Label(model.t("Local service disconnected", "本机服务已断开"), systemImage: "exclamationmark.triangle")
                    .foregroundStyle(.secondary)
                Button(model.t("Reconnect", "重新连接")) { model.refresh(manual: true) }
                    .disabled(model.refreshing || model.performingAction)
            }.font(.callout)
        } else if model.performingAction {
            ProgressView().controlSize(.small)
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

private enum SetupStep: Int, CaseIterable {
    case github, repositories, devices, test

    static func next(_ model: NativePanelModel) -> SetupStep? {
        if !model.status.flag("configured") { return model.githubApps.isEmpty ? .github : .repositories }
        guard model.connections.count == 1, model.connections.first?.unavailable == false else { return nil }
        if (model.datasets["readiness"]?["members"] as? Int ?? 0) == 0 { return .devices }
        return model.datasets["smoke"]?.value("status") == "no_test" ? .test : nil
    }

    func title(_ model: NativePanelModel) -> String {
        switch self {
        case .github: return model.t("Connect GitHub", "授权 GitHub")
        case .repositories: return model.t("Select repository", "选择仓库")
        case .devices: return model.t("Assign devices", "分配设备")
        case .test: return model.t("Run a test", "运行验收")
        }
    }
}

private struct SetupProgress: View {
    @ObservedObject var model: NativePanelModel
    let step: SetupStep

    var body: some View {
        ViewThatFits(in: .horizontal) {
            HStack(spacing: 8) {
                ForEach(SetupStep.allCases, id: \.rawValue) { item in
                    if item != .github { Image(systemName: "chevron.right").foregroundStyle(.secondary) }
                    if item == step && item == .test && model.section != .overview {
                        Button(item.title(model)) { model.navigate(.overview) }.buttonStyle(.link)
                    } else {
                        Text(item.title(model)).fontWeight(item == step ? .bold : .regular)
                            .foregroundStyle(item == step ? Color.accentColor : Color.secondary)
                    }
                }
            }.fixedSize()
            Text("\(step.rawValue + 1) / 4 · " + step.title(model))
        }.font(.callout).padding(12)
    }
}

// All empty pages use the same path back to GitHub or an existing installation.
private struct ConnectStart: View {
    @ObservedObject var model: NativePanelModel
    var body: some View {
        let needsAuth = model.githubApps.isEmpty
        Button(needsAuth ? model.t("Connect GitHub…", "授权 GitHub…") : model.t("Select repository…", "选择仓库…")) {
            model.navigate(needsAuth ? .github : .repository)
        }.buttonStyle(.borderedProminent)
    }
}

struct NativeCoordinatorView: View {
    @ObservedObject var model: NativePanelModel
    let section: NativeSection

    var body: some View {
        VStack(spacing: 0) {
            if let step = SetupStep.next(model) {
                SetupProgress(model: model, step: step)
                Divider()
            }
            page
        }
    }

    @ViewBuilder private var page: some View {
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
    @State private var checkedWorkflow: SmokeWorkflow?
    private var canRunSmoke: Bool {
        !model.busy && !paused && hasMembers && !["running", "pending_cleanup"].contains(smoke.value("status"))
    }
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
                          "尚未分配设备。请为仓库选择 Runner 池才能接单。"), systemImage: "person.2")
            Button(model.t("Assign Runner Pool…", "分配 Runner 池…")) { model.navigate(.pools) }
        } else if model.devices.isEmpty {
            Button(model.t("Invite your first device…", "邀请第一台设备…")) { model.navigate(.devices) }
                .buttonStyle(.borderedProminent)
        } else if !hasMembers {
            Button(model.t("Add devices to this pool…", "向此 Runner 池添加成员…")) { model.navigate(.pools) }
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
            if configured, let data = model.datasets["jobs"]?["dashboard"] as? Record,
               DashboardSummary(data: data).visible {
                RepositoryDashboard(model: model, data: data, paused: paused)
            }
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
                    LabeledContent(model.t("Active jobs in this repository", "当前仓库的活动任务"),
                                   value: current?.record.value("active_leases") ?? model.status.value("active_leases"))
                    if model.connections.count > 1 {
                        LabeledContent(model.t("Active jobs across all repositories", "所有仓库的活动任务"), value: model.status.value("active_leases"))
                    }
                } else {
                    Text(model.t("Connect a private GitHub repository to start scheduling jobs on your devices.", "连接私有 GitHub 仓库后，即可把任务分配到你的设备。"))
                    ConnectStart(model: model)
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
                            if let labels = row.record["labels"] as? [String], !labels.isEmpty {
                                Text("runs-on · " + labels.joined(separator: ", "))
                                    .font(.caption.monospaced()).textSelection(.enabled)
                            }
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
                             : model.t("Pair a device and assign it to this repository’s pool before running a test.", "请先配对设备并分配到此仓库的 Runner 池。"))
                            .font(.callout).foregroundStyle(.secondary)
                    }
                    Picker(model.t("Architecture", "架构"), selection: $testArch) {
                        Text(model.t("Automatic", "自动选择")).tag("auto"); Text("ARM64").tag("arm64"); Text("x64").tag("x64")
                    }
                    HStack {
                        if checkedWorkflow == nil || checkedWorkflow == .ready {
                            // The service checks the workflow before each dispatch.
                            Button(checkedWorkflow == nil ? model.t("Check and Run Test", "检查并运行验收") : model.t("Run Test", "运行验收")) {
                                model.perform("smoke-run", ["arch": testArch])
                            }.disabled(!canRunSmoke)
                        } else if let workflow = checkedWorkflow {
                            Text(stateName(workflow.rawValue, model)).foregroundStyle(.orange)
                        }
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
        .onChange(of: model.resultRevision) { _, _ in
            if model.lastCommand == "smoke-setup" { checkedWorkflow = SmokeWorkflow(rawValue: model.result.value("status")) }
        }
        .sheet(isPresented: $showingSmokeSetup) {
            SmokeSetupSheet(model: model, architecture: testArch, canRun: canRunSmoke)
        }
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

private enum SmokeWorkflow: String {
    case ready, missing, disabled, different

    var link: String {
        switch self {
        case .ready: return "file_url"
        case .missing: return "new_file_url"
        case .disabled: return "actions_url"
        case .different: return "file_url"
        }
    }

    func action(_ model: NativePanelModel) -> String {
        switch self {
        case .ready: return model.t("View workflow on GitHub", "在 GitHub 查看工作流")
        case .missing: return model.t("Create prefilled workflow on GitHub", "在 GitHub 创建已预填的工作流")
        case .disabled: return model.t("Enable in GitHub Actions", "在 GitHub Actions 中启用")
        case .different: return model.t("Review conflicting file on GitHub", "在 GitHub 核对同名文件")
        }
    }
}

private struct SmokeSetupSheet: View {
    @ObservedObject var model: NativePanelModel
    let architecture: String
    let canRun: Bool
    @Environment(\.dismiss) private var dismiss
    private var info: Record { model.lastCommand == "smoke-setup" ? model.result : [:] }
    var body: some View {
        VStack(alignment: .leading, spacing: 16) {
            Text(model.t("Smoke workflow", "验收工作流")).font(.title2).bold()
            Text(".github/workflows/smoke.yml").font(.body.monospaced()).textSelection(.enabled)
            let workflow = SmokeWorkflow(rawValue: info.value("status"))
            if !model.errorMessage.isEmpty {
                Text(model.errorMessage).foregroundStyle(.red).textSelection(.enabled)
            } else if let workflow, !model.busy {
                LabeledContent(model.t("Status", "状态"), value: stateName(workflow.rawValue, model))
                if !info.value("branch").isEmpty { LabeledContent(model.t("Branch", "分支"), value: info.value("branch")) }
                GitHubLink(title: workflow.action(model), destination: info.value(workflow.link))
                if (workflow == .missing || workflow == .different) && !info.value("template").isEmpty {
                    HStack {
                        Button(model.t("Copy YAML", "复制 YAML")) { copyText(info.value("template")) }
                        Button(model.t("Save YAML…", "导出 YAML…")) { saveText(info.value("template"), named: "smoke.yml", type: .yaml) }
                    }
                }
                if workflow == .ready && canRun {
                    Button(model.t("Run Test", "运行验收")) {
                        dismiss()
                        model.perform("smoke-run", ["arch": architecture])
                    }.disabled(model.busy)
                }
            }
            HStack {
                SheetConnection(model: model)
                if !model.disconnected {
                    Button(model.t("Check Again", "重新检查")) { model.perform("smoke-setup") }.disabled(model.busy)
                }
                Spacer()
                Button(model.t("Done", "完成")) { dismiss() }.keyboardShortcut(.cancelAction)
            }
        }.padding(24).frame(width: 460)
    }
}

// MARK: - Selected repository dashboard

private extension Dictionary where Key == String, Value == Any {
    func section(_ key: String) -> Record { self[key] as? Record ?? [:] }
    func number(_ key: String) -> Double? { (self[key] as? NSNumber)?.doubleValue }
    func countText(_ key: String) -> String { value(key).isEmpty ? "—" : value(key) }
    func price(_ key: String) -> String {
        guard let amount = number(key), amount.isFinite else { return "—" }
        // Even-sized samples can produce half a thousandth of a dollar.
        let scaled = abs(amount) * 1000
        let precision = abs(scaled.rounded() - scaled) > 0.00001 ? 4 : 3
        return (amount < 0 ? "−" : "") + String(format: "US$%.*f", precision, abs(amount))
    }
    func seconds(_ key: String) -> String {
        guard let value = number(key), value >= 0, value.isFinite else { return "—" }
        return String(format: value.rounded() == value ? "%.0f s" : "%.1f s", value)
    }
}

private struct DashboardSummary {
    let data: Record
    var hasRoutedRuns: Bool { !data.section("routed").isEmpty }
    func comparisonData(routeOnly: Bool) -> Record {
        routeOnly && hasRoutedRuns ? data.section("routed") : data
    }
    var visible: Bool {
        (data.number("local_jobs") ?? 0) > 0 || (data.section("pool").number("devices") ?? 0) > 0 ||
            !data.rows("health").isEmpty
    }
    // A scan can already have retained hosted samples before its first pass finishes.
    var hasHistory: Bool {
        !data.value("hosted_synced_at").isEmpty || (data.number("hosted_jobs") ?? 0) > 0 ||
            (data.number("route_jobs") ?? 0) > 0
    }
    var localShare: String {
        guard let value = data.number("local_percent"), (0...100).contains(value), hasHistory else { return "—" }
        return String(format: "%.1f%%", value)
    }
    func hostedCount(today: Bool = false) -> String {
        hasHistory ? data.countText(today ? "today_hosted" : "hosted_jobs") : "—"
    }

    // Only compare like stages. The server omits unavailable timings rather
    // than treating a missing timestamp as an instant start.
    func delta(_ stage: String, percentile: String) -> String {
        guard let local = data.section("local").section(stage).number(percentile),
              let hosted = data.section("hosted").section(stage).number(percentile),
              hosted > 0, local >= 0 else { return "—" }
        return Self.change((local - hosted) * 100 / hosted)
    }

    static func change(_ value: Double?) -> String {
        guard let value, value.isFinite else { return "—" }
        return String(format: value == 0 ? "%.1f%%" : "%+.1f%%", value)
    }

    static func shared(_ pool: Record, memory: Bool) -> String {
        let field = memory ? "memory_mib" : "cpus"
        guard let used = pool.number("used_" + field) else { return "—" }
        func amount(_ value: Double) -> String {
            memory ? String(format: "%.1f", value / 1024) : String(format: "%.0f", value)
        }
        // The numerator includes every online device. Never compare it
        // with a ceiling supplied by only part of the pool.
        let ceiling = pool.number("reporting") == pool.number("online") ? pool.number("max_" + field) : nil
        let limit = ceiling.flatMap { $0 > 0 ? amount($0) : nil } ?? "—"
        return amount(used) + " / " + limit + (memory ? " GiB" : " vCPU")
    }
}

private struct DashboardHealth {
    let message: String
    let button: String
    let destination: NativeSection?

    init(code: String, model: NativePanelModel) {
        let t = model.t
        switch code {
        case "github_auth":
            message = t("Check GitHub access", "请检查 GitHub 授权")
            button = t("GitHub Connections…", "GitHub 连接…")
            destination = .github
        case "github_sync":
            message = t("GitHub sync failed", "GitHub 同步失败")
            button = t("Check queue", "检查队列")
            destination = nil
        case "hosted_sync", "history", "cleanup", "hosted_after_failure":
            switch code {
            case "hosted_after_failure": message = t("Hosted pass after local failure", "本地失败后在托管端通过")
            case "cleanup": message = t("VM deletions awaiting confirmation", "虚拟机删除尚未确认")
            case "history": message = t("Job history needs attention", "任务记录需要检查")
            default: message = t("Hosted history sync failed", "托管记录同步失败")
            }
            button = t("Job history…", "任务记录…")
            destination = .jobs
        default:
            switch code {
            case "offline": message = t("Missing recent heartbeats", "设备心跳超时")
            case "disk": message = t("Low disk space", "设备磁盘空间不足")
            case "device_error": message = t("Runner needs attention", "共享端需要检查")
            default: message = t("Review Runner status", "请查看共享端状态")
            }
            button = t("Devices…", "设备…")
            destination = .devices
        }
    }
}

private struct RepositoryDashboard: View {
    @ObservedObject var model: NativePanelModel
    let data: Record
    let paused: Bool
    private var summary: DashboardSummary { DashboardSummary(data: data) }
    private var pool: Record { data.section("pool") }
    private var issues: [Record] { data.rows("health") }
    private func t(_ en: String, _ zh: String) -> String { model.t(en, zh) }

    private func metric(_ title: String, _ value: String, _ detail: String) -> some View {
        VStack(alignment: .leading, spacing: 4) {
            Text(title).font(.callout).foregroundStyle(.secondary)
            Text(value).font(.title2.weight(.semibold)).monospacedDigit().lineLimit(1).minimumScaleFactor(0.75)
            Text(detail).font(.caption).foregroundStyle(.secondary).fixedSize(horizontal: false, vertical: true)
        }
        .frame(maxWidth: .infinity, alignment: .leading)
        .accessibilityElement(children: .combine)
    }

    private func counts(today: Bool) -> String {
        let local = data.countText(today ? "today_local" : "local_jobs")
        let cloud = summary.hostedCount(today: today)
        return t("\(local) local · \(cloud) hosted", "本地 \(local) · 托管 \(cloud)")
    }

    var body: some View {
        Section {
            LabeledContent(t("Completed today", "今日已完成"), value: counts(today: true))
            HStack(alignment: .top, spacing: 12) {
                metric(t("Local share", "本地占比"), summary.localShare, counts(today: false))
                let count = data.countText("comparable_local")
                metric(t("Est. savings", "预计节省"), data.price("net_usd"),
                       t("\(count) local jobs matched", "本地可比任务 \(count) 个"))
                let active = model.disconnected || (pool.number("devices") ?? 0) == 0 ? "—" :
                    pool.countText("online") + " / " + pool.countText("devices")
                metric(t("Devices online", "在线设备"), active, t("Current pool", "当前 Runner 池"))
            }.padding(.vertical, 4)
            if data.number("net_usd") != nil {
                Text(t("Estimated at list prices with only route fees deducted. Included minutes and discounts affect your bill.",
                       "按托管标价估算，仅扣除 route 费用。实际账单还取决于免费额度和折扣。"))
                    .font(.caption).foregroundStyle(.secondary)
            }
            if paused {
                Label(t("Repository paused. Showing retained data.", "仓库已暂停，显示已保留的数据。"),
                      systemImage: "pause.circle").font(.callout).foregroundStyle(.secondary)
            } else if !summary.hasHistory || data.flag("partial") || data.flag("sync_failed") {
                Label(summary.hasHistory
                      ? t("Partial history. Shares and estimates may change.", "记录尚不完整，占比与估算金额可能变化。")
                      : data.number("local_jobs") == 0
                          ? t("Complete a local job to start comparing.", "完成首个本地任务后即可开始比较。")
                          : t("Waiting for GitHub-hosted history.", "正在等待 GitHub 托管记录。"),
                      systemImage: "info.circle").font(.callout).foregroundStyle(.secondary)
            }
            if let change = data.number("weighted_run_change_percent") {
                LabeledContent(t("Local execution vs. Hosted", "本地执行耗时相对托管"),
                               value: DashboardSummary.change(change))
                Text(t("Same job mix. Positive values mean longer local runs. Route time is separate.",
                       "按相同任务分布比较。正值表示本地耗时较长，route 耗时单列。"))
                    .font(.caption).foregroundStyle(.secondary)
            }
            ReportButton(model: model)
        } header: {
            HStack {
                Text(t("Dashboard", "仪表盘"))
                Spacer()
                Text(t("Last 30 days", "近 30 天")).font(.caption).foregroundStyle(.secondary)
            }
        }
        if !paused && !model.disconnected {
            health
        }
    }

    @ViewBuilder private var health: some View {
        if !issues.isEmpty || (pool.number("devices") ?? 0) > 0 {
            Section(t("Pool and connection health", "Runner 池与连接状态")) {
                if issues.isEmpty {
                    Label(t("No issues reported", "未报告异常"), systemImage: "checkmark.circle")
                        .foregroundStyle(.secondary)
                }
                ForEach(DataRow.make(issues, key: "code")) { item in
                    let check = DashboardHealth(code: item.id, model: model)
                    LabeledContent {
                        Button(check.button) {
                            if let destination = check.destination { model.navigate(destination) }
                            else { model.perform("queue") }
                        }.disabled(check.destination == nil && model.busy)
                    } label: {
                        VStack(alignment: .leading, spacing: 3) {
                            Label(check.message + " · " + item.record.countText("count"),
                                  systemImage: "exclamationmark.triangle").foregroundStyle(.orange)
                            if item.id == "hosted_after_failure" {
                                Text(t("Compare both attempts’ logs on GitHub.", "请到 GitHub 对比两次尝试的日志。"))
                                    .font(.caption).foregroundStyle(.secondary)
                            }
                        }
                    }
                }
                if let online = pool["online"] as? Int, online > 0 {
                    DisclosureGroup {
                        let free = capacityText(pool["free_cpus"] as? Int ?? 0, pool["free_memory_mib"] as? Int ?? 0)
                        LabeledContent(t("Available for new jobs", "新任务可用"), value: free)
                        let reporting = pool.countText("reporting")
                        Text(t("Across this Coordinator’s repositories. \(reporting) of \(online) online devices reported limits. A pool limit needs all reports. Load and sharing rules can reduce availability.",
                               "统计本管理端所有仓库在该池的分配。在线 \(online) 台中有 \(reporting) 台上报额度，全部上报后才显示上限。负载和共享规则也会降低可用资源。"))
                            .font(.caption).foregroundStyle(.secondary)
                    } label: {
                        LabeledContent(t("Allocated / limit", "已分配 / 上限"),
                            value: DashboardSummary.shared(pool, memory: false) + " · " + DashboardSummary.shared(pool, memory: true))
                    }
                }
            }
        }
    }
}

private struct ReportButton: View {
    @ObservedObject var model: NativePanelModel
    @State private var presented = false

    var body: some View {
        Button { presented = true } label: {
            Label(model.t("Cost and performance…", "成本与性能…"), systemImage: "chart.bar")
        }.sheet(isPresented: $presented) { JobInsightsPanel(model: model) }
    }
}

private struct TimingComparison: View {
    @ObservedObject var model: NativePanelModel
    let data: Record
    let percentile: String
    var includeVM = false

    private func sample(_ side: String, _ stage: String) -> String {
        let bucket = data.section(side).section(stage)
        guard let samples = bucket["samples"] as? Int, samples > 0 else { return "—" }
        return "\(bucket.seconds(percentile)) · n=\(samples)"
    }

    private func row(_ stage: String, _ title: String) -> some View {
        GridRow {
            Text(title)
            Text(sample("local", stage))
            Text(sample("hosted", stage))
            Text(DashboardSummary(data: data).delta(stage, percentile: percentile))
        }
    }

    var body: some View {
        Grid(alignment: .trailing, horizontalSpacing: 16, verticalSpacing: 7) {
            GridRow {
                Text(model.t("Stage", "阶段")).gridColumnAlignment(.leading)
                Text(model.t("Local", "本地"))
                Text("GitHub Hosted")
                Text(model.t("Local Δ", "本地差异"))
            }.fontWeight(.medium).foregroundStyle(.secondary)
            row("queue", model.t("Created to start", "创建至开始"))
            row("run", model.t("Execution", "执行"))
            row("total", model.t("Created to finish", "创建至完成")).fontWeight(.semibold)
            if includeVM {
                Divider()
                row("setup", model.t("VM preparation", "虚拟机准备"))
                row("cleanup", model.t("Finish to deletion", "完成至删除"))
            }
        }.font(.callout).monospacedDigit().padding(.vertical, 4)
    }
}

private struct JobInsightsPanel: View {
    @ObservedObject var model: NativePanelModel
    @Environment(\.dismiss) private var dismiss
    @State private var percentile = "p50"
    @State private var showPerformance = false
    @State private var routeOnly = false
    private var report: Record { model.datasets["jobs"] ?? [:] }
    private var summary: DashboardSummary { DashboardSummary(data: report.section("dashboard")) }
    private var data: Record { summary.comparisonData(routeOnly: routeOnly) }
    private var savings: Record { report.section("savings") }
    private var insights: Record { report.section("insights") }
    private func t(_ en: String, _ zh: String) -> String { model.t(en, zh) }

    var body: some View {
        VStack(alignment: .leading, spacing: 0) {
            HStack {
                VStack(alignment: .leading, spacing: 4) {
                    Text(t("Cost and performance", "成本与性能")).font(.title2.bold())
                    Text(model.status.value("repository") + t(" · Last 30 days", " · 近 30 天"))
                        .lineLimit(1).truncationMode(.middle).foregroundStyle(.secondary)
                }
                Spacer()
                if !data.isEmpty {
                    Picker(t("Report", "报告"), selection: $showPerformance) {
                        Text(t("Costs", "成本")).tag(false)
                        Text(t("Performance", "性能")).tag(true)
                    }.labelsHidden().pickerStyle(.segmented).fixedSize()
                }
                Button(t("Done", "完成")) { dismiss() }.keyboardShortcut(.cancelAction)
            }.padding([.horizontal, .top], 18)
            Form {
                SheetConnection(model: model)
                if !data.isEmpty {
                    coverage
                    if showPerformance { performance } else { costs }
                }
                if !savings.isEmpty && !showPerformance { reference }
            }.formStyle(.grouped).textSelection(.enabled).id(showPerformance)
        }.frame(width: 640, height: 490)
    }

    @ViewBuilder private var coverage: some View {
        Section {
            if summary.hasRoutedRuns {
                Picker(t("Compare", "对比范围"), selection: $routeOnly) {
                    Text(t("Last 30 days", "近 30 天")).tag(false)
                    Text(t("Only runs with route", "仅含 route 的运行")).tag(true)
                }.pickerStyle(.segmented)
            }
            let local = data.countText("local_jobs")
            let hosted = DashboardSummary(data: data).hostedCount()
            LabeledContent(t("Completed jobs", "已完成任务"), value: t("\(local) local · \(hosted) hosted", "本地 \(local) · 托管 \(hosted)"))
            if let count = data["hosted_after_failure"] as? Int, count > 0 {
                LabeledContent(t("Local failures later passing on GitHub Hosted", "本地失败后在托管端通过"), value: String(count))
            }
            Text(routeOnly && summary.hasRoutedRuns
                 ? t("Includes reruns of workflows with an identified route job in the last 30 days. Counts include all matching shards and exclude route jobs.",
                     "统计近 30 天内含已识别 route 任务的运行及其重跑。包含匹配系列的全部分片，route 任务单列。")
                 : t("Hosted counts include standard GitHub Linux jobs in the same workflow and job series, including all shards. Failures and reruns count. Routing jobs are separate.",
                     "托管统计含本地同工作流、同任务系列的 GitHub 标准 Linux 任务，覆盖全部分片。含失败与重跑，调度任务单独计算。"))
                .font(.callout).foregroundStyle(.secondary)
            if data.flag("sync_failed") {
                Label(t("Hosted sync failed. Showing retained data.", "托管记录同步失败，显示已保留的数据。"), systemImage: "exclamationmark.triangle")
            } else if !DashboardSummary(data: data).hasHistory && (data.number("local_jobs") ?? 0) > 0 {
                Text(t("Waiting for the first hosted sync.", "正在等待首次同步托管记录。"))
            } else if data.flag("partial") {
                Text(t("History is partial. Comparisons and estimates may change.", "记录尚不完整，对比结果和估算金额可能变化。"))
            }
            if !data.value("hosted_synced_at").isEmpty {
                LabeledContent(t("Hosted history synced", "托管记录同步时间"), value: localDate(data.value("hosted_synced_at")))
            }
            if !report.value("warning").isEmpty { Text(report.value("warning")).foregroundStyle(.orange) }
        }
    }

    private var costs: some View {
        Section(t("Estimated value at GitHub list prices", "按 GitHub 标价估算")) {
            LabeledContent(t("Estimate after route fees", "仅扣除 route 费用后的预估净额"), value: data.price("net_usd")).fontWeight(.semibold)
            let matches = data.countText("comparable_local"), minutes = data.countText("matched_minutes")
            LabeledContent(t("Local replacement · \(matches) jobs · ≈\(minutes) min", "本地替代托管 · \(matches) 个任务 · 约 \(minutes) 分钟"),
                           value: data.price("estimated_usd"))
            if DashboardSummary(data: data).hasHistory {
                let routes = data.countText("route_jobs"), routeMinutes = data.countText("route_minutes")
                LabeledContent(t("Routing · \(routes) jobs · \(routeMinutes) min", "路由调度 · \(routes) 个任务 · \(routeMinutes) 分钟"),
                               value: data.price("route_usd"))
                let hosted = data.countText("hosted_minutes")
                LabeledContent(t("Hosted jobs · \(hosted) min", "已运行的托管任务 · \(hosted) 分钟"),
                               value: data.price("hosted_minutes_usd"))
            }
            Text(t("Local successes use the median cost of successful hosted jobs with the exact same workflow and job names, including the shard number. Only identified route fees are deducted. Hosted job costs are shown separately. Included minutes, discounts and local costs affect actual savings.",
                   "按托管成功样本的费用中位数估算本地成功任务的替代价值，名称匹配到工作流、任务和具体分片。仅扣除已识别的 route 费用，已运行的托管费用单列。免费额度、折扣和本地成本影响实际节省金额。"))
                .font(.callout).foregroundStyle(.secondary)
        }
    }

    @ViewBuilder private var performance: some View {
        Section(t("Time comparison", "耗时对比")) {
            Picker(t("Percentile", "分位数"), selection: $percentile) {
                Text(t("P50 · median", "P50 · 中位数")).tag("p50")
                Text("P95").tag("p95")
            }.pickerStyle(.segmented)
            let local = data.countText("comparable_local"), hosted = data.countText("comparable_hosted")
            Text(t("Pooled successes · \(local) local · \(hosted) hosted", "汇总成功样本 · 本地 \(local) · 托管 \(hosted)"))
            TimingComparison(model: model, data: data, percentile: percentile, includeVM: true)
            let route = data.section("route_runtime")
            if (route.number("samples") ?? 0) > 0 {
                LabeledContent(t("Route time · separate job", "route 耗时 · 独立任务"),
                               value: route.seconds(percentile) + " · n=" + route.countText("samples"))
            }
            Text(t("Compares successful jobs with the same workflow, job and shard names. A positive change means more time locally. Waits can include dependencies and VM preparation. VM rows use all available local observations. Hardware and revisions can differ.",
                   "仅对比同工作流、同任务名、同分片的成功记录。正值表示本地用时较长。等待可能包含前置依赖和虚拟机准备。虚拟机两行使用全部可用的本地记录。设备规格与代码版本可能不同。"))
                .font(.callout).foregroundStyle(.secondary)
            if data.number("weighted_run_change_percent") != nil || data.number("weighted_total_change_percent") != nil {
                let run = DashboardSummary.change(data.number("weighted_run_change_percent"))
                let total = DashboardSummary.change(data.number("weighted_total_change_percent"))
                LabeledContent(t("Same job mix", "按相同任务分布对比"),
                               value: t("Execution \(run) · Created to finish \(total)", "执行 \(run) · 创建至完成 \(total)"))
                    .monospacedDigit()
                Text(t("The table can skew toward different shards on each side. This comparison uses the hosted median for each successful local job and stays fixed when switching percentiles.",
                       "上表两端的分片占比可能不同。此处用每个本地成功任务对比同名分片的托管中位耗时，按本地成功次数加权。切换分位数不影响该结果。"))
                    .font(.callout).foregroundStyle(.secondary)
            }
            if data.rows("comparisons").isEmpty {
                Text(t("Run the same workflow and job successfully on both platforms to compare times.",
                       "同一工作流的同名任务在两端都有成功记录后即可对比。")).foregroundStyle(.secondary)
            } else {
                DisclosureGroup(t("Compare by job", "按任务对比")) {
                    ForEach(DataRow.make(data.rows("comparisons"))) { item in
                        let job = item.record
                        VStack(alignment: .leading, spacing: 6) {
                            Text(job.value("workflow") + " / " + job.value("name")).fontWeight(.medium)
                            TimingComparison(model: model, data: job, percentile: percentile)
                            Text(t("Estimated replacement value", "预计替代价值") + " · " + job.price("estimated_usd"))
                                .font(.callout).foregroundStyle(.secondary)
                        }.padding(.vertical, 6)
                    }
                }
            }
        }
    }

    @ViewBuilder private func timing(_ key: String, _ label: String) -> some View {
        if let item = insights[key] as? Record {
            LabeledContent(label) {
                Text([item.value("workflow"), item.value("name"), item.value("arch")].joined(separator: " / ")).lineLimit(1)
                Text(item.value("median_seconds") + " s · n=" + item.value("samples")).monospacedDigit().fontWeight(.medium)
            }
        }
    }

    private var reference: some View {
        Section(t("All local jobs · Last 30 days", "近 30 天全部本地任务")) {
            DisclosureGroup(t("Same-runtime estimate", "按本地时长估算")) {
                LabeledContent(savings.countText("jobs") + t(" jobs · ", " 个任务 · ") + savings.countText("minutes") + " min",
                               value: savings.price("estimated_usd"))
                Text(t("Separate reference only. Prices local runtimes as hosted Linux minutes, rounding each job up. Never add this to the net estimate.",
                       "仅供参考。按本地时长和托管 Linux 标价计算，每个任务向上取整到分钟。请勿将此值与预计节省金额相加。"))
                    .font(.callout).foregroundStyle(.secondary)
                Text("x64 · " + savings.value("x64_minutes") + " min × " + savings.price("x64_usd_per_minute"))
                Text("ARM64 · " + savings.value("arm64_minutes") + " min × " + savings.price("arm64_usd_per_minute"))
                if savings.flag("history_at_limit") || savings.value("excluded") != "0" {
                    Text(t("History may be incomplete. Unpriced jobs", "历史可能不完整。无法估价的任务数") + " " + savings.value("excluded")).foregroundStyle(.orange)
                }
            }
            DisclosureGroup(t("Slowest stages by median time", "各阶段中位耗时最长的任务")) {
                timing("longest_wait", t("Created to started", "创建至开始"))
                timing("longest_setup", t("VM preparation", "虚拟机准备"))
                timing("longest_run", t("Execution", "任务执行"))
                Text(t("Requires three successes per workflow, job and architecture.", "同工作流、任务和架构至少成功三次才会显示。"))
                    .font(.callout).foregroundStyle(.secondary)
            }
            LabeledContent(t("Passed on retry", "重跑后通过"), value: insights.countText("passed_on_retry"))
        }
    }
}

private enum WorkflowMode: CaseIterable {
    case local, smart, variable, mixed

    init(smart: Bool, hosted: Bool) {
        self = smart ? (hosted ? .mixed : .smart) : (hosted ? .variable : .local)
    }

    var needsRoute: Bool { self == .smart || self == .mixed }
    var usesVariable: Bool { self == .variable || self == .mixed }

    func title(_ model: NativePanelModel) -> String {
        switch self {
        case .local: return model.t("Local only", "仅本地")
        case .smart: return model.t("Smart Fallback", "智能兜底")
        case .variable: return model.t("Legacy variable", "兼容旧变量")
        case .mixed: return model.t("Both for separate workflows", "不同工作流分别使用两种兜底")
        }
    }
}

private struct WorkflowOptions: View {
    @ObservedObject var model: NativePanelModel
    @Binding var hosted: Bool
    @Binding var smart: Bool
    let trustedBranches: Bool
    @State private var matrixExample = false
    @State private var previewVariable = false
    private var mode: WorkflowMode { WorkflowMode(smart: smart, hosted: hosted) }
    private var savedMode: WorkflowMode {
        WorkflowMode(smart: model.status.flag("smart_fallback"), hosted: model.status.flag("hosted_fallback"))
    }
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

    @ViewBuilder private var smartGuide: some View {
        Text(model.t("A route job runs on ubuntu-latest. If Coordinator is offline, a PR is ineligible or no local runner is ready within 120 seconds, the job also uses ubuntu-latest. Both can use paid GitHub minutes.",
                     "route 任务在 ubuntu-latest 上运行。管理端离线、PR 不符合条件或本地 Runner 在 120 秒内未就绪时，后续任务也用 ubuntu-latest。两者都可能消耗付费分钟。"))
        Text(model.t("Grant Commit statuses read and write and Contents read. Only enable this if you trust everyone who can write commit statuses.",
                     "请授予 Commit statuses 读写和 Contents 只读权限。仅在信任所有可写提交状态的人员时启用。"))
            .font(.callout).foregroundStyle(.secondary)
        if !model.status.flag("smart_fallback") || model.status.flag("trusted_branches") != trustedBranches {
            Label(model.t("Verify and save to generate YAML for this branch policy.",
                          "请先验证并保存，再复制与当前分支策略匹配的 YAML。"), systemImage: "info.circle")
        } else {
            Picker(model.t("Workflow example", "工作流示例"), selection: $matrixExample) {
                Text(model.t("Single job", "单个任务")).tag(false)
                Text(model.t("Eight-job matrix", "8 分片矩阵")).tag(true)
            }.pickerStyle(.segmented)
            Text(model.t("Add route under jobs, add it to needs and replace runs-on. Keep the job ID, steps, dependencies and event filters.",
                         "在 jobs 下添加 route，把它加入 needs，替换 runs-on。保留任务 ID、步骤、依赖和触发条件。"))
            if !trustedBranches {
                Text(model.t("With this branch policy all PRs go to GitHub.", "按当前分支策略，所有 PR 都走 GitHub 托管。"))
            }
            if matrixExample {
                Text(model.t("Set slots to the shard count (1–16). After the first runner is ready, the route waits up to 10 more seconds within the same time limit.",
                             "将 slots 设为分片数（1–16）。首台 Runner 就绪后，路由最多再等 10 秒，不延长总时限。"))
            }
            snippet(model.status.value(matrixExample ? "smart_fallback_matrix_yaml" : "smart_fallback_yaml"), model.t("Copy workflow example", "复制工作流示例"))
            DisclosureGroup(model.t("Dependencies and reruns", "依赖与重跑")) {
                Text(model.t("Give each job or parallel matrix its own route and unique key. Give route the same dependencies as the job. Avoid delayed approvals and max-parallel. A full rerun requests fresh runners. Rerunning a shard alone uses GitHub-hosted Linux.",
                             "每个任务或并行矩阵单独设置一个路由和唯一 key。给路由加上原任务的依赖，避免等待审批或设置 max-parallel。完整重跑会重新申请设备。单独重跑分片会交给 GitHub 托管。"))
            }
        }
    }

    @ViewBuilder private var variableGuide: some View {
        Text(model.t("New runs use GitHub after repeated capacity shortages. Offline, the last destination stays in effect. This variable cannot check PR eligibility. Keep untrusted PRs on GitHub with workflow conditions.",
                     "连续检测到设备容量不足后，新运行走 GitHub 托管。离线时沿用上次去向。变量无法判断 PR 是否可信，请用工作流条件将不可信 PR 留在 GitHub。"))
        Text(model.t("Grant Variables read and write. Select an architecture and at most 2 vCPUs and 8 GiB. Auto Architecture uses x64 for hosted jobs. Verify and save to create and manage SPAREMILL_HOSTED automatically.",
                     "授予 Variables 读写权限，选择架构和不超过 2 核、8 GiB 的规格。自动架构在托管时使用 x64。点「验证并保存」后自动创建并维护 SPAREMILL_HOSTED。"))
            .font(.callout).foregroundStyle(.secondary)
        if routing.flag("enabled") {
            LabeledContent(model.t("Last synced destination", "上次同步去向"), value: target)
            if !routing.value("error").isEmpty { Text(routing.value("error")).foregroundStyle(.orange) }
            snippet(routing.value("runs_on"), model.t("Copy runs-on", "复制 runs-on"))
        }
        Label(model.t("GitHub may bill for hosted Linux. Stop Coordinator before manually resetting SPAREMILL_HOSTED to local. Never put tokens in this variable.",
                      "托管 Linux 可能收费。手动把 SPAREMILL_HOSTED 重置为 local 前先停用管理端。请勿在变量中填写令牌。"), systemImage: "exclamationmark.triangle")
            .font(.callout).foregroundStyle(.orange)
        GitHubLink(title: model.t("Open repository variables", "打开仓库变量"), destination: "https://github.com/" + model.status.value("repository") + "/settings/variables/actions")
    }

    private var routingSection: some View {
        Section(model.t("Workflow routing", "工作流路由")) {
            Picker(model.t("Routing mode", "路由模式"), selection: Binding(
                get: { mode }, set: { choice in
                    smart = choice.needsRoute
                    hosted = choice.usesVariable
                    previewVariable = false
                }
            )) {
                ForEach(WorkflowMode.allCases, id: \.self) { item in Text(item.title(model)).tag(item) }
            }
            Text(model.t("Saving changes this repository’s policy. Update each workflow on GitHub yourself.",
                         "保存只会调整仓库策略。请自行在 GitHub 修改每个工作流。"))
                .font(.callout).foregroundStyle(.secondary)
            if savedMode.needsRoute && !smart {
                Label(model.t("Remove route and its dependency from your YAML. Jobs still using route will run on GitHub.",
                              "请从 YAML 移除 route 及对应依赖。仍在使用 route 的任务会走 GitHub 托管。"), systemImage: "exclamationmark.triangle")
                    .foregroundStyle(.orange)
            }
            if savedMode.usesVariable && !hosted {
                Text(model.t("Replace references to SPAREMILL_HOSTED before disabling variable fallback.",
                             "停用变量兜底前请先替换工作流中对 SPAREMILL_HOSTED 的引用。"))
            }
            if mode == .mixed {
                Text(model.t("Both permission sets are required. Choose one example per workflow.",
                             "需要同时授予两组权限。每个工作流只使用一种示例。"))
                Picker(model.t("Show example", "显示示例"), selection: $previewVariable) {
                    Text(WorkflowMode.smart.title(model)).tag(false)
                    Text(WorkflowMode.variable.title(model)).tag(true)
                }.pickerStyle(.segmented)
            }
            if mode == .local {
                Text(model.t("Jobs wait when Coordinator is offline or the pool is full. Use this label only for trusted events. Route other PRs to GitHub in the workflow.",
                             "管理端离线或 Runner 池已满时任务会等待。仅对可信事件使用此标签，在工作流中将其他 PR 留在 GitHub 托管。"))
                snippet("runs-on: sparemill", model.t("Copy runs-on", "复制 runs-on"))
            } else if mode == .variable || (mode == .mixed && previewVariable) {
                variableGuide
            } else {
                smartGuide
            }
        }
    }

    var body: some View {
        routingSection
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
            if report["dashboard"] is Record || report["savings"] is Record {
                ReportButton(model: model).padding(.horizontal).padding(.bottom, 10)
            }
            if let count = report["unmatched_leases"] as? Int, count > 0 {
                Label(model.t("Device records without a matching GitHub job · \(count)",
                              "还有 \(count) 条设备记录未匹配到 GitHub 任务"), systemImage: "info.circle")
                    .font(.callout).foregroundStyle(.secondary).padding(.horizontal)
            }
            if !report.value("warning").isEmpty { Text(report.value("warning")).font(.callout).foregroundStyle(.secondary).padding(.horizontal) }
            if jobs.isEmpty {
                Spacer()
                if !model.status.flag("configured") {
                    ConnectStart(model: model).frame(maxWidth: .infinity)
                } else if !entries.isEmpty {
                    EmptyLine(icon: "magnifyingglass", text: model.t("No matching jobs", "没有匹配的任务")).frame(maxWidth: .infinity)
                } else {
                    EmptyLine(icon: "clock", text: model.t("Local jobs appear here once matched to GitHub.", "本地任务与 GitHub 匹配后会显示在这里。")).frame(maxWidth: .infinity)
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
                            Text([("created_to_start_seconds", model.t("to start", "等待开始")), ("vm_preparation_seconds", model.t("VM setup", "准备")), ("job_run_seconds", model.t("execution", "执行")), ("cleanup_seconds", model.t("to deletion", "至删除"))]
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

private extension DataRow {
    func inviteName(_ model: NativePanelModel) -> String {
        let name = record.value("recipient")
        return name.isEmpty ? model.t("Invitation ", "邀请 ") + id.prefix(6) : name
    }

    var pendingInvite: Bool { record.value("status") == "pending" }
    var canCopyInvite: Bool { pendingInvite && record.flag("can_copy") }

    var deviceName: String { record.value("name") + " · " + id.prefix(8) }

    func revokeWarning(_ model: NativePanelModel) -> String {
        let active: String
        if let count = record["active_assignments"] as? Int, count >= 0 {
            active = model.t("Active assignments across all repositories · \(count)", "所有仓库的活动任务共 \(count) 项")
        } else {
            active = model.t("Active assignment count unknown", "当前任务数未知")
        }
        return deviceName + "\n" + active + "\n\n" + model.t(
            "Revoking access now interrupts running jobs on this device. For a planned removal, pause sharing in Runner and wait for cleanup first. Rejoining requires a new invitation.",
            "立即撤销会中断这台设备上正在执行的任务。常规下线请先在 Runner 暂停共享，等清理完成后再撤销。重新加入需要新邀请。")
    }
}

private struct CoordinatorDevices: View {
    @ObservedObject var model: NativePanelModel
    @State private var inviteSheet = false
    @State private var issued: [DataRow] = []
    @State private var showIssued = false
    @State private var confirmRevoke: DataRow?
    @State private var confirmReissue: DataRow?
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
                            Text(row.deviceName).fontWeight(.medium).textSelection(.enabled)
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
                        .disabled(model.busy)
                    }.padding(.vertical, 3)
                }
                if !model.status.flag("configured") {
                    ConnectStart(model: model)
                } else {
                    Button { model.errorMessage = ""; inviteSheet = true } label: {
                        Label(model.t("Invite Devices…", "邀请设备…"), systemImage: "plus")
                    }.buttonStyle(.borderedProminent).disabled(model.busy)
                }
                if model.status.flag("configured") {
                    Button(model.t("Manage Runner Pools…", "管理 Runner 池…")) { model.navigate(.pools) }
                }
            } header: { Text(model.t("Paired devices", "已配对设备")) }
            Section(model.t("Invitations", "邀请")) {
                if invitations.isEmpty { EmptyLine(icon: "envelope", text: model.t("No invitations", "暂无邀请")) }
                ForEach(invitations) { row in
                    HStack {
                        VStack(alignment: .leading, spacing: 3) {
                            Text(row.inviteName(model))
                            Text(stateName(row.record.value("status"), model) + (row.record.value("device_name").isEmpty ? "" : " · "+row.record.value("device_name")))
                                .font(.caption).foregroundStyle(.secondary)
                        }
                        Spacer()
                        if row.canCopyInvite {
                            Button(copiedID == row.id ? model.t("Copied", "已复制") : model.t("Copy invitation", "复制邀请")) {
                                model.perform("invite-copy", ["id":row.id])
                            }.disabled(model.busy)
                        }
                        if row.record.value("status") != "used" {
                            Menu {
                                Button(row.pendingInvite ? model.t("Reissue…", "重新签发…") : model.t("Reissue", "重新签发")) {
                                    if row.pendingInvite { confirmReissue = row }
                                    else { model.perform("invite-reissue", ["id":row.id]) }
                                }
                                .disabled(!model.status.flag("configured"))
                                if row.pendingInvite {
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
                                Text(row.inviteName(model))
                                Spacer()
                                Button(copiedID == row.id ? model.t("Copied", "已复制") : model.t("Copy invitation", "复制邀请")) {
                                    copyText(line); copiedID = row.id
                                }.disabled(line.isEmpty || !invitations.contains { $0.id == row.id && $0.pendingInvite })
                            }
                        }
                    }
                }.frame(maxHeight: 260)
                HStack { Spacer(); Button(model.t("Done", "完成")) { showIssued = false }.keyboardShortcut(.defaultAction) }
            }.padding(24).frame(width: 470)
        }
        .alert(model.t("Reissue this invitation?", "重新签发邀请？"),
               isPresented: Binding(get: { confirmReissue != nil }, set: { if !$0 { confirmReissue = nil } }), presenting: confirmReissue) { row in
            Button(model.t("Reissue", "重新签发"), role: .destructive) {
                model.perform("invite-reissue", ["id":row.id])
            }.disabled(model.busy)
            Button(model.t("Cancel", "取消"), role: .cancel) {}
        } message: { row in
            Text(row.inviteName(model) + "\n" + model.t("The old invitation will stop working immediately. Send the replacement privately.",
                                                        "旧邀请将立即失效。请私下发送新邀请。"))
        }
        .alert(model.t("Revoke access?", "撤销访问权限？"), isPresented: Binding(get: { confirmRevoke != nil }, set: { if !$0 { confirmRevoke = nil } }), presenting: confirmRevoke) { row in
            Button(model.t("Revoke now", "立即撤销"), role: .destructive) {
                model.perform(revokeCommand, ["id":row.id]); confirmRevoke = nil
            }.disabled(model.busy)
            Button(model.t("Cancel", "取消"), role: .cancel) { confirmRevoke = nil }
        } message: { row in
            if revokeCommand == "revoke" {
                Text((devices.first { $0.id == row.id } ?? row).revokeWarning(model))
            } else { Text(row.inviteName(model) + "\n" + model.t("This invitation can no longer be used.", "此邀请将不能再用于配对。")) }
        }
        .onChange(of: model.resultRevision) { _, _ in
            if model.lastCommand == "invite-copy" {
                let id = model.result.value("id")
                copiedID = id
                DispatchQueue.main.asyncAfter(deadline: .now() + 2) { if copiedID == id { copiedID = "" } }
            }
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
            Button(model.t("Enable Serve", "开启 Serve")) { check("setup-serve", ["confirmed":"true"]) }.disabled(model.busy)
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
                SheetConnection(model: model)
                Spacer(); Button(model.t("Cancel", "取消")) { dismiss() }.keyboardShortcut(.cancelAction).disabled(model.performingAction)
                Button(model.t("Create invitations", "创建邀请")) {
                    var fields = ["mode":mode]
                    if mode == "team" { fields["address"] = address.trimmingCharacters(in: .whitespacesAndNewlines) }
                    if namedBatch { fields["recipients"] = names } else { fields["count"] = String(count) }
                    model.perform("invite", fields)
                }.keyboardShortcut(.defaultAction).disabled(model.busy || (mode == "team" && endpoint.isEmpty) || (namedBatch && !(1...50).contains(recipientCount)))
            }.padding([.horizontal,.bottom])
        }.frame(width: 540, height: 550)
        .interactiveDismissDisabled(model.performingAction)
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
        default: return pools.first { $0.id == id }?.name ?? t("Unavailable pool", "Runner 池不可用")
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
            }.disabled(model.busy)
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
            if model.connections.isEmpty { ConnectStart(model: model) }
            if !model.connections.isEmpty || !model.pools.isEmpty || !model.devices.isEmpty {
                poolControls
            } else {
                DisclosureGroup(model.t("Prepare an empty pool first", "先创建空的 Runner 池")) {
                    Button(model.t("Create Pool…", "创建 Runner 池…")) { edit(RunnerPool()) }.disabled(model.busy)
                }
            }
            if !model.connections.isEmpty { access }
            poolList
        }.formStyle(.grouped)
        .sheet(item: $editing) { pool in PoolEditor(model: model, pool: pool) }
        .confirmationDialog(model.t("Delete this pool?", "删除此 Runner 池？"),
                            isPresented: Binding(get: { deleting != nil }, set: { if !$0 { deleting = nil } }),
                            titleVisibility: .visible, presenting: deleting) { pool in
            Button(model.t("Delete Pool", "删除 Runner 池"), role: .destructive) {
                model.perform("pool-delete", ["id":pool.id, "previous_name":pool.name,
                                              "previous_devices":pool.devices.sorted().joined(separator: ",")])
            }.disabled(model.busy)
            Button(model.t("Cancel", "取消"), role: .cancel) {}
        } message: { pool in
            Text(pool.name + "\n" + model.t("Devices will stay paired.", "设备仍会保持配对。"))
        }
    }

    private var poolControls: some View {
        Section {
            Text(model.t("Choose which paired devices can run each repository’s jobs. A device can belong to more than one pool. Changes apply to new jobs.",
                         "为各仓库指定可接单的已配对设备。同一台设备可加入多个池。变更只影响新任务。"))
                .foregroundStyle(.secondary)
            HStack {
                Button { edit(RunnerPool()) } label: {
                    Label(model.t("Create Pool…", "创建 Runner 池…"), systemImage: "plus")
                }.buttonStyle(.borderedProminent).disabled(model.busy)
                Button(model.t("Devices & Invitations…", "设备与邀请…")) { model.navigate(.devices) }
            }
        }
    }

    @ViewBuilder private var poolList: some View {
        if !model.pools.isEmpty {
            Section(model.t("Pools", "Runner 池")) {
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
                            Button(model.t("Delete Pool…", "删除 Runner 池…"), role: .destructive) {
                                deleting = pool
                            }.disabled(!assigned.isEmpty)
                        } label: { Image(systemName: "ellipsis.circle") }
                        .menuStyle(.borderlessButton).fixedSize().accessibilityLabel(model.t("Pool actions", "Runner 池操作"))
                        .help(assigned.isEmpty ? model.t("Pool actions", "Runner 池操作") : model.t("Move all repositories before deleting this pool.", "请先为所有关联仓库更换 Runner 池，再删除此池。"))
                    }.padding(.vertical, 3).disabled(model.busy)
                }
            }
        }
    }

    private var access: some View {
        Section {
            ForEach(model.connections.filter(\.selected) + model.connections.filter { !$0.selected }) { item in
                PoolAssignment(model: model, repository: item)
            }
        } header: {
            Text(model.t("Repository access", "仓库访问权限"))
        } footer: {
            Text(model.t("New repositories start with no devices. All devices includes Macs paired in the future.",
                         "新仓库默认没有可用设备。「所有设备」也包括将来配对的 Mac。"))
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
            LabeledContent(model.t("Pool name", "Runner 池名称")) {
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
                             "Runner 池或设备已变更，请重新打开编辑窗口查看最新信息。")).foregroundStyle(.orange)
            } else if trimmed.unicodeScalars.count > 64 {
                Text(model.t("Use up to 64 characters.", "名称最多 64 个字符。")).foregroundStyle(.orange)
            } else if !model.errorMessage.isEmpty {
                Text(model.errorMessage).foregroundStyle(.orange).textSelection(.enabled)
            }
            HStack {
                SheetConnection(model: model)
                Spacer()
                Button(model.t("Cancel", "取消")) { dismiss() }.keyboardShortcut(.cancelAction)
                Button(creating ? model.t("Create", "创建") : model.t("Save", "保存")) {
                    var fields = ["id":pool.id, "name":trimmed, "devices":selected.sorted().joined(separator: ",")]
                    if !creating {
                        fields["previous_devices"] = pool.devices.sorted().joined(separator: ",")
                        fields["previous_name"] = pool.name
                    }
                    model.perform("pool-save", fields)
                }.keyboardShortcut(.defaultAction).disabled(model.busy || !valid)
            }
        }
        .disabled(model.performingAction)
        .padding(22).frame(width: 510, height: 410)
        .interactiveDismissDisabled(model.performingAction)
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
                    if model.keychainAvailable {
                        Text(model.t("Already have an App ID and PEM key? Import the installation without signing in.",
                                     "已有 App ID 和 PEM 私钥？可直接导入，无需登录 GitHub。"))
                            .font(.callout).foregroundStyle(.secondary)
                    }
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
                Button(model.t("Cancel Setup", "取消设置"), role: .destructive) { model.perform("github-cancel") }.disabled(model.busy)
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
                SheetConnection(model: model)
                Spacer()
                Button(model.t("Cancel", "取消")) { dismiss() }.keyboardShortcut(.cancelAction)
                Button(model.t("Continue to GitHub", "前往 GitHub")) {
                    model.perform("github-connect", ["account_type": accountType,
                                                     "organization": accountType == "organization" ? org : "",
                                                     "variables_write": String(variables),
                                                     "smart_fallback_permissions": String(smartPermissions),
                                                     "workflow_read": String(preview)])
                }.keyboardShortcut(.defaultAction)
                    .disabled(model.busy || (accountType == "organization" && !validOrganization) || !model.keychainAvailable)
            }
        }
        .disabled(model.performingAction)
        .padding(24).frame(width: 520, height: 480)
        .interactiveDismissDisabled(model.performingAction)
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
        guard !model.busy, key.selection == .ready, model.keychainAvailable else { return false }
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
                SheetConnection(model: model)
                Spacer()
                Button(model.t("Cancel", "取消")) { key.clear(); dismiss() }.keyboardShortcut(.cancelAction)
                Button(actionTitle) { submit() }
                    .keyboardShortcut(.defaultAction).disabled(!canSubmit)
            }
        }
        .disabled(model.performingAction)
        .padding(24).frame(width: 540, height: 490)
        .interactiveDismissDisabled(model.performingAction)
        .onChange(of: model.disconnected) { _, offline in
            if offline {
                key.clear()
                inspected = nil
                installationID = ""
            }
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
            Button(model.t("Check Again", "重新检查")) { inspect() }.disabled(model.busy)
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
            }.disabled(model.busy)
            Button(model.t("Cancel", "取消"), role: .cancel) {}
        } message: {
            Text(connection.name + "\n" + model.t("Coordinator will move this connection’s local key into this Mac’s Keychain. The App and its permissions on GitHub stay the same.",
                                               "管理端会将此连接的本地私钥移至本机钥匙串。GitHub 上的应用及授权范围保持不变。"))
        }
        .confirmationDialog(model.t("Disconnect ", "断开连接 ") + connection.name + model.t("?", "？"),
                            isPresented: $confirming, titleVisibility: .visible) {
            Button(model.t("Disconnect", "断开连接"), role: .destructive) { perform("disconnect") }.disabled(model.busy)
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
        let slug = item.record.value("app_slug")
        let auth = item.record.value("auth_mode") == "app" ? (slug.isEmpty ? "GitHub App" : "GitHub App · " + slug) : "PAT"
        let details = auth + " · " + model.poolName(item.poolID)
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
                if !model.connections.isEmpty {
                    Button(model.t("GitHub Connections…", "GitHub 连接…")) { model.navigate(.github) }
                } else if model.githubApps.isEmpty {
                    ConnectStart(model: model)
                }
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

// The service gives its first-repository preference to the first name
// in the request. Keep the user's choice stable across filters and reloads.
private func repositoryOrder(_ names: Set<String>, first: String?) -> [String] {
    guard let first, names.contains(first) else { return names.sorted() }
    return [first] + names.subtracting([first]).sorted()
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
    @State private var preferredFirst: String?
    @State private var search = ""
    private var firstScheduling: Bool {
        !model.status.flag("configured") && model.status.flag("smart_scheduling")
    }
    private var ordered: [String] {
        repositoryOrder(selected, first: firstScheduling ? preferredFirst : nil)
    }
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
                if firstScheduling {
                    if useApp, let first = ordered.first {
                        if selected.count > 1 {
                            Picker(model.t("Smart Scheduling for one repository", "仅为此仓库开启智能调度"), selection: Binding(
                                get: { first }, set: { preferredFirst = $0 }
                            )) {
                                ForEach(selected.sorted(), id: \.self) { Text($0).tag($0) }
                            }
                        } else {
                            LabeledContent(model.t("Smart Scheduling", "智能调度"), value: first)
                        }
                    } else if !useApp && repositoryParts(repo).count == 2 {
                        LabeledContent(model.t("Smart Scheduling", "智能调度"), value: repositoryParts(repo).joined(separator: "/"))
                    }
                }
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
                SheetConnection(model: model)
                Spacer()
                Button(model.t("Cancel", "取消")) { dismiss() }
                    .keyboardShortcut(.cancelAction).disabled(model.performingAction)
                Button(useApp ? model.t("Connect (\(selected.count))", "连接（\(selected.count)）") : model.t("Verify and Connect", "验证并连接")) {
                    connect()
                }.keyboardShortcut(.defaultAction).disabled(model.busy || !valid)
            }
        }
        .padding(22).frame(width: 550, height: firstScheduling ? 550 : 510)
        .interactiveDismissDisabled(model.performingAction)
        .onAppear {
            if useApp { fetch(from: sourceID) }
        }
        .onChange(of: model.pools) { before, after in
            guard poolID != "none" && poolID != "all" else { return }
            if before.first(where: { $0.id == poolID }) != after.first(where: { $0.id == poolID }) {
                poolID = "none"
                model.errorMessage = model.t("Pool membership changed. Review the pool before connecting.",
                                             "Runner 池成员已变动，请重新确认 Runner 池后再连接。")
            }
        }
        .onChange(of: selected) { _, names in
            if !names.contains(preferredFirst ?? "") { preferredFirst = names.sorted().first }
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
            if model.disconnected {
                EmptyLine(icon: "network.slash", text: model.t("Reconnect to load repositories.", "重新连接后可加载仓库。"))
                    .frame(maxWidth: .infinity, maxHeight: .infinity)
            } else if model.busy {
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
                    if checked {
                        if selected.isEmpty { preferredFirst = name }
                        selected.insert(name)
                    } else { selected.remove(name) }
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
            return model.t("Pool members · ", "Runner 池成员 · ") + model.members(pool)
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
                "repositories": ordered.joined(separator: "\n")])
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
        let savedSmart = configured && model.status.flag("smart_fallback")
        let savedVariables = configured && model.status.flag("hosted_fallback")
        VStack(alignment: .leading, spacing: 9) {
            if !model.status.value("app_setup_error").isEmpty {
                Text(model.status.value("app_setup_error")).foregroundStyle(.orange).textSelection(.enabled)
            }
            if stage == "exchanging" {
                ProgressView(model.t("Saving the key locally…", "正在本机保存私钥…"))
            } else {
                if canResume {
                    Text(model.t("Choose “Only select repositories” and select only ", "在 GitHub 选择「Only select repositories」，仅勾选 ") + model.status.value("app_repository"))
                } else if stage == "creating" {
                    Text(model.t("Confirm creation on GitHub. Choose “Only select repositories” and select only ", "在 GitHub 确认创建，选择「Only select repositories」，仅勾选 ") + repo)
                } else {
                    Text(model.t("Create a private GitHub App. Coordinator saves its key in this Mac’s Keychain and switches this repository after verification.", "创建私有 GitHub App。管理端会将私钥保存到本机钥匙串，验证成功后为此仓库切换授权。"))
                    Text(model.t("Administration read and write registers temporary runners. Actions read and write enables jobs, tests and retries.", "Administration 读写权限用于注册临时 Runner，Actions 读写权限用于接单、验收和重试。")).font(.callout).foregroundStyle(.secondary)
                    if savedSmart {
                        Text(model.t("Smart Fallback is enabled. The App needs read and write access to Commit statuses and read access to Contents.",
                                     "已保存的智能兜底策略还需要 Commit statuses 读写和 Contents 只读权限。"))
                    } else {
                        Toggle(contentsReadLabel(model), isOn: $preview)
                    }
                    if savedVariables {
                        Text(model.t("Variable-based fallback is enabled. The App needs read and write access to Variables.",
                                     "已保存的仓库变量兜底策略还需要 Variables 读写权限。"))
                    }
                    Text(model.t("On GitHub, choose “Only select repositories” and select only ", "在 GitHub 选择「Only select repositories」，仅勾选 ") + repo)
                    if edited {
                        Text(model.t("Save or revert changes before connecting.", "请先保存或还原更改，再连接 GitHub App。"))
                            .font(.callout).foregroundStyle(.secondary)
                    }
                }
                HStack {
                    if setupActive { ProgressView().controlSize(.small) }
                    if stage != "creating" {
                        Button(canResume ? model.t("Continue installation", "继续安装") : model.t("Connect with GitHub App", "连接 GitHub App")) {
                            token = ""
                            model.perform("app-connect", ["repository":repo, "workflow_read":String(preview)])
                        }.buttonStyle(.borderedProminent)
                        .disabled(model.busy || !loaded || repository.count != 2 || (!canResume && (edited || !model.keychainAvailable)))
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
                        LabeledContent(selected.name, value: model.poolName(selected.poolID))
                        if selected.poolID == "none" {
                            Text(model.t("Choose a pool to allow devices to receive jobs from this repository.", "请选择 Runner 池，允许成员接收此仓库的任务。"))
                                .foregroundStyle(.secondary)
                        }
                        Button(model.t("Manage access in Runner Pools…", "到「Runner 池」管理访问权限…")) { model.navigate(.pools) }
                    }
                }
                if configured || !stage.isEmpty {
                    settings
                } else {
                    Section(model.t("First repository", "第一个仓库")) {
                        Toggle(model.t("Smart Scheduling", "智能调度"), isOn: Binding(
                            get: { model.status.flag("smart_scheduling") },
                            set: { model.perform("first-scheduling", ["enabled": String($0)]) }
                        )).disabled(model.busy)
                        Text(model.t("Choose a device and VM size automatically for the first repository you connect. You can change this later in Job defaults.",
                                     "为第一个接入的仓库自动选择设备和虚拟机规格。连接后可在「任务默认设置」中更改。"))
                            .font(.callout).foregroundStyle(.secondary)
                    }
                }
            }.formStyle(.grouped).disabled(model.performingAction)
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
                LabeledContent(model.t("Connected with", "当前连接方式"), value: usingApp ? (hasApp ? "GitHub App · " + model.status.value("app_slug") : "GitHub App") : model.t("Personal access token (PAT)", "个人访问令牌（PAT）"))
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
        if scheduling.followsDefaultOnSave(cpus) {
            Text(model.t("Saving will reset the previous minimum of \(scheduling.minimumCPUs) vCPUs to follow the new job default (\(cpus)).",
                         "保存后，原先的最低 \(scheduling.minimumCPUs) 核会改为跟随任务默认值（\(cpus) 核）。"))
                .font(.callout).foregroundStyle(.secondary)
        }
        if scheduling.enabled {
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
            Text(model.t("An explicit size label such as sparemill-4cpu-8gib always uses its exact size.", "指定规格的标签（如 sparemill-4cpu-8gib）始终按指定规格运行。")).font(.callout).foregroundStyle(.secondary).textSelection(.enabled)
        }
        if configured {
            WorkflowOptions(model: model, hosted: $hosted, smart: $smartFallback, trustedBranches: trustedBranches, docker: $docker)
            Section(model.t("Workflows", "工作流")) {
                Button(model.t("Review repository workflows…", "查看仓库工作流…")) {
                    model.errorMessage = ""
                    showWorkflows = true
                }.disabled(edited || model.busy)
                if edited {
                    Text(model.t("Save or revert your changes before reviewing workflows. Suggestions use saved settings.",
                                 "请先保存或还原更改。工作流建议将依据已保存的设置生成。"))
                        .foregroundStyle(.secondary).font(.callout)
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

private func workflowDestination(_ row: Record, smart: Bool, model: NativePanelModel) -> String {
    let path: String
    switch row.value("routing") {
    case "local": path = model.t("Local only", "仅本地")
    case "conditional": path = model.t("Local for eligible events, original runner otherwise", "符合条件时本地运行，其他事件保留原环境")
    case "variable": path = model.t("Uses the SPAREMILL_HOSTED variable", "根据 SPAREMILL_HOSTED 变量选择")
    default: return model.t("Review manually", "需手动核对")
    }
    return smart ? path + model.t(" · Smart Fallback requires route", " · 智能兜底需另配 route") : path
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
    @State private var reviewRevision = ""
    private var stale: Bool { reviewRevision != model.status.value("configuration_revision") }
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
                if stale {
                    HStack {
                        Label(model.t("Saved settings changed.", "已保存的仓库设置有变化。"), systemImage: "arrow.clockwise")
                        Button(model.t("Analyze again", "重新分析")) { analyze(file, pasted: usedPaste) }.disabled(model.busy)
                    }
                } else if model.status.flag("smart_fallback") {
                    Label(model.t("For Smart Fallback, use the route example in Repositories → Workflow routing. Replacing runs-on alone skips the readiness check.",
                                  "智能兜底请用「仓库 → 工作流路由」中的 route 示例。仅替换 runs-on 会跳过就绪检查。"),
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
                List(DataRow.make(stale ? [] : review.rows("jobs"), key:"key")) { row in
                    VStack(alignment: .leading, spacing: 4) {
                        Text(row.record.value("name")).fontWeight(.medium)
                        Text(workflowDestination(row.record, smart: model.status.flag("smart_fallback"), model: model))
                            .font(.callout).foregroundStyle(.secondary)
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
                SheetConnection(model: model)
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
        reviewRevision = model.status.value("configuration_revision")
        usedPaste = pasted
        var fields = ["id":file.id]
        if pasted { fields["source"] = source }
        model.perform("workflow-review", fields)
    }
}

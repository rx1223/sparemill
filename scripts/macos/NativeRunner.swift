import AppKit
import SwiftUI

// Shared by the overview and menu. Only local VM counters cross this boundary.
struct LocalRunnerActivity {
    let stage: String
    let running: Int
    let limit: Int
    let started: Date?
    let allocation: String?

    init?(_ value: Any?, now: Date = Date()) {
        guard let data = value as? [String: Any], let count = data["running_count"] as? Int else { return nil }
        stage = data["stage"] as? String ?? "idle"
        running = max(0, count)
        limit = max(1, data["max_runners"] as? Int ?? 1)
        let elapsed = max(0, data["elapsed_seconds"] as? Int ?? 0)
        started = running > 0
            ? (RunnerDate.parse(data["started_at"] as? String ?? "") ?? now.addingTimeInterval(-Double(elapsed)))
            : nil
        if let cpu = data["allocated_cpu"] as? Int, cpu > 0,
           let memory = data["allocated_memory_mib"] as? Int, memory > 0 {
            let size = memory % 1024 == 0 ? "\(memory / 1024) GiB" : "\(memory) MiB"
            allocation = "\(cpu) vCPU · \(size)"
        } else { allocation = nil }
    }

    var count: String { "\(running) / \(limit)" }

    func duration(at now: Date) -> String {
        guard let started else { return "—" }
        let seconds = max(0, Int(now.timeIntervalSince(started)))
        return String(format: "%02d:%02d:%02d", seconds / 3600, seconds / 60 % 60, seconds % 60)
    }
}

struct NativeRunnerView: View {
    @ObservedObject var model: NativePanelModel
    let section: NativeSection

    @State private var invitation = ""
    @State private var coordinatorAddress = ""
    @State private var deviceName = ""
    @State private var showPairing = false
    @State private var repairID: String?
    @State private var showPairingOptions = false
    @State private var copiedDiagnostics = false

    private func t(_ en: String, _ zh: String) -> String { model.t(en, zh) }
    private func string(_ key: String) -> String { model.status[key] as? String ?? "" }
    private func flag(_ key: String) -> Bool { model.status[key] as? Bool ?? false }
    private func number(_ key: String) -> Int { model.status[key] as? Int ?? 0 }
    private var paired: Bool { flag("paired") }
    private var activity: String { string("activity") }
    private var localActivity: LocalRunnerActivity? {
        model.disconnected ? nil : LocalRunnerActivity(model.status["local_activity"])
    }
    private var state: String { string("state") }
    private var needsInvitation: Bool { string("coordinator_state") == "access_denied" }
    private var canPair: Bool { state == "paused" }
    private var primary: NativeConnection? { model.connections.first(where: { $0.selected }) }
    private var canAdd: Bool { (canPair || flag("can_pause")) && string("resume_at").isEmpty }

    var body: some View {
        Group {
            if model.status["state"] == nil {
                ProgressView(t("Connecting to Runner…", "正在连接共享端…"))
                    .frame(maxWidth: .infinity, maxHeight: .infinity)
            } else if section == .resources {
                RunnerResources(model: model)
            } else {
                Form {
                    if section == .connection {
                        connection
                    } else if paired {
                        sharing
                        capacity
                    } else {
                        pairingForm
                    }
                }
                .formStyle(.grouped)
            }
        }
        .sheet(isPresented: $showPairing, onDismiss: clearPairingDraft) {
            VStack(alignment: .leading, spacing: 0) {
                HStack {
                    Text(repairID == nil ? t("Add Coordinator", "添加管理端") : t("Pair again", "重新配对")).font(.title2.bold())
                    Spacer()
                    Button(t("Cancel", "取消")) { showPairing = false }.disabled(model.busy)
                        .keyboardShortcut(.cancelAction)
                }
                .padding()
                Divider()
                if !model.errorMessage.isEmpty {
                    Label(model.errorMessage, systemImage: "exclamationmark.triangle")
                        .foregroundStyle(.orange).padding(.horizontal)
                }
                Form { pairingForm }.formStyle(.grouped).disabled(model.busy)
            }
            .frame(width: 480, height: 410)
            .interactiveDismissDisabled(model.busy)
        }
        .onChange(of: model.resultRevision) { _, _ in
            if model.lastCommand == "pair" {
                clearPairingDraft()
                showPairing = false
                model.navigate(model.connections.count > 1 ? .connection : .overview)
            }
        }
        .onChange(of: paired) { _, connected in
            clearPairingDraft()
            showPairing = false
            if !connected { model.navigate(.connection) }
        }
        .onChange(of: primary?.id) { _, id in
            if let repairID, id != repairID { showPairing = false; clearPairingDraft() }
        }
        .disabled(model.busy)
    }

    private var statusPresentation: (String, String, Color) {
        if model.disconnected { return (t("Reconnecting…", "正在重新连接…"), "arrow.triangle.2.circlepath", .secondary) }
        if localActivity?.stage == "cleaning" {
            return (t("Cleaning up the VM", "正在回收虚拟机"), "arrow.triangle.2.circlepath", .accentColor)
        }
        if localActivity?.stage == "preparing" {
            return (t("Preparing the VM", "正在准备虚拟机"), "gearshape.2.fill", .accentColor)
        }
        switch activity {
        case "working": return (t("Runner active", "Runner 运行中"), "cpu.fill", .accentColor)
        case "waiting_for_job": return (t("Ready for a job", "正在等待任务"), "checkmark.circle.fill", .green)
        case "waiting_for_connection": return (t("All teams paused", "全部团队已暂停"), "pause.circle.fill", .secondary)
        case "waiting_for_power": return (t("Waiting for power", "等待接通电源"), "powerplug.fill", .orange)
        case "waiting_for_idle": return (t("Waiting for the Mac to be idle", "等待 Mac 空闲"), "moon.fill", .orange)
        case "waiting_for_disk": return (t("Waiting for disk space", "等待磁盘空间"), "internaldrive.fill", .orange)
        case "waiting_for_schedule": return (t("Outside sharing hours", "尚未到共享时段"), "clock.fill", .secondary)
        case "waiting_for_capacity": return (t("Waiting for available resources", "等待可用资源"), "memorychip.fill", .orange)
        case "cleaning", "recovering": return (t("Cleaning up the VM", "正在回收虚拟机"), "arrow.triangle.2.circlepath", .accentColor)
        case "draining": return (t("Finishing the current job", "正在完成当前任务"), "hourglass", .orange)
        case "error": return (t("Runner needs attention", "共享端需要处理"), "exclamationmark.circle.fill", .orange)
        case "connecting", "accepting": return (t("Connecting to Coordinator", "正在连接管理端"), "arrow.triangle.2.circlepath", .accentColor)
        default: return (t("Sharing paused", "已暂停共享"), "pause.circle.fill", .secondary)
        }
    }

    @ViewBuilder private var sharing: some View {
        Section {
            HStack(spacing: 14) {
                let (title, symbol, color) = statusPresentation
                Image(systemName: symbol).font(.system(size: 32, weight: .regular))
                    .foregroundStyle(color).accessibilityHidden(true)
                VStack(alignment: .leading, spacing: 3) {
                    Text(title).font(.title3.weight(.semibold))
                    Text(string("name")).foregroundStyle(.secondary)
                }
                Spacer()
                if flag("can_start") {
                    Button(t("Start sharing", "开始共享")) { model.perform("start") }.buttonStyle(.borderedProminent)
                } else if flag("can_set_timer") {
                    pauseMenu
                } else if flag("can_recover") {
                    Button(t("Retry cleanup", "重试回收")) { model.perform("recover") }
                }
            }.padding(.vertical, 5)
            if let local = localActivity {
                LabeledContent {
                    Text(local.count).monospacedDigit().fontWeight(.medium)
                } label: { Label(t("Active runners on this Mac", "本机运行中的 Runner"), systemImage: "desktopcomputer") }
                if let start = local.started {
                    LabeledContent {
                        TimelineView(.periodic(from: start, by: 1)) { context in
                            Text(local.duration(at: context.date)).monospacedDigit()
                        }
                    } label: { Label(local.running > 1 ? t("Longest elapsed time", "最长运行时间") : t("Elapsed time", "已运行时间"), systemImage: "timer") }
                    .help(t("Includes time waiting for GitHub after the temporary runner starts.", "从临时 Runner 启动时计时，包括等待 GitHub 分配的时间。"))
                }
                if let allocation = local.allocation {
                    LabeledContent {
                        Text(allocation).monospacedDigit()
                    } label: { Label(local.limit > 1 ? t("Total VM allocation", "虚拟机分配总量") : t("Allocated to VM", "已分配给虚拟机"), systemImage: "cpu") }
                }
            }
            if needsInvitation {
                LabeledContent(t("Device authorization", "设备授权")) {
                    if canPair {
                        Button(t("Pair again…", "重新配对…")) { openPairing(repair: primary) }
                    } else { Text(t("Pause sharing to pair again.", "暂停共享后可重新配对。")) }
                }
            }
            if !model.disconnected && localActivity?.started == nil && !string("message").isEmpty {
                Text(string("message")).font(.callout).foregroundStyle(.secondary).textSelection(.enabled)
            }
            if !needsInvitation && !string("next_action").isEmpty && string("next_action") != string("message") {
                Text(string("next_action")).font(.callout).foregroundStyle(.secondary)
            }
            if let resume = RunnerDate.parse(string("resume_at")) {
                LabeledContent(t("Resumes", "恢复时间")) { Text(resume.formatted(date: .abbreviated, time: .shortened)) }
                Button(t("Keep paused", "保持暂停")) { model.perform("pause") }
            }
        }
        if model.connections.count > 1 || activity == "waiting_for_connection" {
            Section(t("Team connections", "团队连接")) {
                let connections = model.connections
                let enabled = connections.filter { !$0.paused && !$0.draining }.count
                LabeledContent(t("Enabled", "已启用"), value: "\(enabled) / \(connections.count)")
                if let primary {
                    LabeledContent(t("Primary Coordinator", "主连接管理端"), value: primary.name)
                }
                Button(t("Manage connections…", "管理连接…")) { model.navigate(.connection) }
            }
        }
    }

    private var pauseMenu: some View {
        Menu(t("Pause sharing", "暂停共享")) {
            Button(t("For one hour", "暂停一小时")) { model.perform("pause", ["for": "1h"]) }
            Button(t("Until tomorrow at 9 AM", "暂停到明早 9 点")) { model.perform("pause", ["until": "tomorrow"]) }
            Divider()
            Button(t("Until I resume", "暂停到手动恢复")) { model.perform("pause") }
        }
        .fixedSize()
    }

    @ViewBuilder private var capacity: some View {
        Section(t("Available to share", "可供共享")) {
            if flag("capacity_known") {
                LabeledContent {
                    Text(t("\(number("shareable_cpu")) of \(number("total_cpu")) cores", "\(number("total_cpu")) 核中可共享 \(number("shareable_cpu")) 核")).monospacedDigit()
                } label: { Label(t("CPU", "CPU"), systemImage: "cpu") }
                LabeledContent {
                    Text("\(RunnerSize.gib(number("shareable_memory_mib"))) / \(RunnerSize.gib(number("total_memory_mib"))) GiB").monospacedDigit()
                } label: { Label(t("Memory", "内存"), systemImage: "memorychip") }
                Button(t("Resource settings…", "资源设置…")) { model.navigate(.resources) }
            } else {
                Text(t("Mac capacity is unavailable.", "暂时无法读取本机容量。")).foregroundStyle(.secondary)
            }
        }
    }

    private var invitationParts: [Substring] { invitation.split(whereSeparator: { $0.isWhitespace }) }
    private var invitationTarget: String {
        invitationParts.count == 2 ? String(invitationParts[0]) : coordinatorAddress.trimmingCharacters(in: .whitespacesAndNewlines)
    }
    private var previewHost: String? {
        guard let url = URLComponents(string: invitationTarget), ["https", "http"].contains(url.scheme?.lowercased() ?? ""),
              let host = url.host, !host.isEmpty, url.user == nil, url.password == nil, url.query == nil, url.fragment == nil,
              url.path == "" || url.path == "/" else { return nil }
        return url.port.map { "\(host):\($0)" } ?? host
    }
    // A later code-only invitation must never inherit a previous team's URL.
    private func clearPairingDraft() {
        invitation = ""
        repairID = nil
        deviceName = ""
        coordinatorAddress = ""
        showPairingOptions = false
    }

    private func openPairing(repair: NativeConnection? = nil) {
        invitation = ""
        repairID = repair?.id
        coordinatorAddress = repair?.name ?? ""
        deviceName = string("name")
        model.errorMessage = ""
        showPairingOptions = false
        showPairing = true
    }
    private func pair(andStart: Bool) {
        guard previewHost != nil, let code = invitationParts.last, [1, 2].contains(invitationParts.count) else { return }
        var fields = [
            "url": invitationTarget, "code": String(code),
            "name": deviceName.isEmpty ? string("name") : deviceName,
            "share": andStart ? "start" : ""
        ]
        if let repairID {
            guard repairID == primary?.id, canPair else { return }
            fields["connection_id"] = repairID
        } else {
            fields["add"] = "true"
        }
        model.perform("pair", fields)
    }

    @ViewBuilder private var pairingForm: some View {
        Section {
            if repairID != nil, let primary {
                Text(t("This replaces the pairing with ", "将替换与此管理端的配对 ") + primary.name)
            } else if paired {
                Text(t("Existing teams stay connected. The new team shares this Mac’s resource limits and schedule.",
                       "保留现有连接。新团队与其他团队共用本机资源上限和共享时段。"))
                if flag("can_pause") {
                    Text(t("This Mac is sharing. The new team can send jobs immediately.", "本机正在共享，新团队可立即派发任务。"))
                        .foregroundStyle(.secondary)
                }
            }
            SecureField(t("Team invitation", "团队邀请"), text: $invitation,
                        prompt: Text(t("Paste the invitation from your administrator", "粘贴管理员发来的邀请")))
            HStack {
                Button {
                    if let value = NSPasteboard.general.string(forType: .string) {
                        invitation = value.split(whereSeparator: { $0.isWhitespace }).joined(separator: " ")
                    }
                } label: { Label(t("Paste invitation", "粘贴邀请"), systemImage: "doc.on.clipboard") }
                if let host = previewHost {
                    Spacer()
                    Text(host).foregroundStyle(.secondary).textSelection(.enabled)
                }
            }
            DisclosureGroup(t("Connection options", "连接选项"), isExpanded: $showPairingOptions) {
                TextField(t("Device name", "设备名称"), text: $deviceName, prompt: Text(string("name")))
                TextField(t("Coordinator address", "管理端地址"), text: $coordinatorAddress, prompt: Text("https://…"))
            }
            HStack {
                Spacer()
                if !paired { Button(t("Pair only", "仅配对")) { pair(andStart: false) } }
                Button(paired ? (repairID == nil ? t("Add Coordinator", "添加管理端") : t("Pair again", "重新配对")) : t("Pair and start sharing", "配对并开始共享")) {
                    pair(andStart: !paired)
                }.buttonStyle(.borderedProminent)
            }
            .disabled(previewHost == nil || ![1, 2].contains(invitationParts.count) || (paired && !(repairID == nil ? canAdd : canPair)))
        } header: {
            Label(t("Team invitation", "团队邀请"), systemImage: "person.2")
        } footer: {
            Text(t("Connect to your company network or VPN before pairing.", "配对前请先连接公司内网或 VPN。"))
        }
    }

    @ViewBuilder private var connection: some View {
        if paired {
            Section {
                ForEach(model.connections) { item in
                    NativeConnectionRow(model: model, item: item, details: connectionDetails(item))
                    if let hint = item.record["connection_hint"] as? String, !hint.isEmpty {
                        Label(hint, systemImage: "exclamationmark.triangle")
                            .font(.callout).foregroundStyle(.orange).fixedSize(horizontal: false, vertical: true)
                    }
                }
                HStack {
                    Button { openPairing() } label: { Label(t("Add Coordinator…", "添加管理端…"), systemImage: "plus") }
                        .disabled(!canAdd)
                    if let primary, !primary.draining {
                        Button(t("Pair primary again…", "重新配对主连接…")) { openPairing(repair: primary) }
                            .disabled(!canPair)
                            .help(t("Pause this Mac first to replace the primary pairing.", "先暂停本机共享，即可替换主连接配对。"))
                    }
                }
                if let resume = RunnerDate.parse(string("resume_at")) {
                    LabeledContent(t("Sharing resumes", "恢复共享"), value: resume.formatted(date: .abbreviated, time: .shortened))
                    Button(t("Cancel timer and stay paused", "取消定时恢复并保持暂停")) { model.perform("pause") }
                } else if canPair {
                    LabeledContent(t("Sharing paused on this Mac", "本机已暂停共享")) {
                        Button(t("Start sharing", "开始共享")) { model.perform("start") }.disabled(!flag("can_start"))
                    }
                } else if flag("can_set_timer") {
                    LabeledContent(t("All teams", "所有团队")) { pauseMenu }
                }
            } header: {
                Text(t("Coordinators", "管理端"))
            } footer: {
                Text(t("All enabled teams share one CPU and memory budget. All VMs count toward one concurrency limit.",
                       "所有已启用的团队共用一份 CPU 和内存额度。所有虚拟机共用一个并发上限。"))
            }
        } else { pairingForm }
        Section(t("Virtual machines", "虚拟机")) {
            LabeledContent("Multipass", value: runtimeLabel)
            if string("multipass_state") == "missing", let url = URL(string: "https://canonical.com/multipass/download/macos") {
                Link(t("Get Multipass", "获取 Multipass"), destination: url)
            }
            Button(t("Check runtime", "检查运行环境")) { model.perform("check-runtime") }
                .disabled(!canPair && state != "error")
        }
        if let report = model.datasets["diagnostics"], !report.isEmpty {
            Section {
                Button {
                    if let data = try? JSONSerialization.data(withJSONObject: report, options: [.prettyPrinted, .sortedKeys]),
                       let text = String(data: data, encoding: .utf8) {
                        NSPasteboard.general.clearContents()
                        copiedDiagnostics = NSPasteboard.general.setString(text, forType: .string)
                    }
                } label: {
                    Label(copiedDiagnostics ? t("Diagnostics copied", "已复制诊断信息") : t("Copy diagnostics for IT", "复制诊断信息给 IT"),
                          systemImage: copiedDiagnostics ? "checkmark" : "doc.on.doc")
                }
            }
        }
    }

    private func connectionDetails(_ item: NativeConnection) -> String {
        var parts = [item.record["name"] as? String ?? "", connectionLabel(item.record["coordinator_state"] as? String ?? "")]
        if let heartbeat = RunnerDate.parse(item.record["last_heartbeat"] as? String ?? ""), heartbeat.timeIntervalSince1970 > 0 {
            parts.append(t("Last contact ", "上次连接 ") + heartbeat.formatted(date: .abbreviated, time: .standard))
        }
        return parts.filter { !$0.isEmpty }.joined(separator: " · ")
    }

    private func connectionLabel(_ value: String) -> String {
        switch value {
        case "connected": return t("Connected", "已连接")
        case "access_denied": return t("Authorization required", "需要重新授权")
        case "unreachable": return t("Unreachable", "无法连接")
        case "unexpected_response": return t("Unexpected response", "响应异常")
        default: return t("Waiting for connection", "等待连接")
        }
    }
    private var runtimeLabel: String {
        switch string("multipass_state") {
        case "missing": return t("Installation required", "需要安装")
        case "ready": return t("Ready", "已就绪")
        case "unavailable": return t("Service unavailable", "服务不可用")
        case "access_denied": return t("Permission required", "需要授权")
        default: return t("Awaiting check", "等待检查")
        }
    }
}

private enum RunnerDate {
    static func parse(_ value: String) -> Date? {
        guard !value.isEmpty else { return nil }
        let formatter = ISO8601DateFormatter()
        if let date = formatter.date(from: value) { return date }
        formatter.formatOptions.insert(.withFractionalSeconds)
        return formatter.date(from: value)
    }
}

private enum RunnerSize {
    static func gib(_ mib: Int) -> String {
        (Double(mib) / 1024).formatted(.number.precision(.fractionLength(0...2)))
    }
}

private struct RunnerHours: Equatable {
    var days = "off"
    var startMinutes = 18 * 60
    var endMinutes = 8 * 60

    init(_ value: String) {
        let sections = value.split(separator: "@")
        guard sections.count == 2 else { return }
        let parts = sections[1].split(separator: "-")
        guard parts.count == 2, let start = Self.minutes(parts[0]), let end = Self.minutes(parts[1]) else { return }
        days = String(sections[0])
        startMinutes = start
        endMinutes = end
    }
    private static func minutes(_ s: Substring) -> Int? {
        let parts = s.split(separator: ":")
        guard parts.count == 2, let h = Int(parts[0]), let m = Int(parts[1]),
              (0..<24).contains(h), (0..<60).contains(m) else { return nil }
        return h * 60 + m
    }
    private func clock(_ minutes: Int) -> String { String(format: "%02d:%02d", minutes / 60, minutes % 60) }
    var schedule: String { days == "off" ? "off" : "\(days)@\(clock(startMinutes))-\(clock(endMinutes))" }
}

private struct RunnerPolicy: Equatable {
    var cpu: Int
    var memoryMiB: Int
    var ac: Bool
    var slots: Int
    var idle: Bool
    var hours: RunnerHours

    init(_ snapshot: [String: Any]) {
        cpu = snapshot["reserve_cpu"] as? Int ?? 0
        memoryMiB = snapshot["reserve_memory_mib"] as? Int ?? 0
        ac = snapshot["only_on_ac"] as? Bool ?? false
        slots = max(1, min(4, snapshot["max_runners"] as? Int ?? 1))
        idle = snapshot["idle_only"] as? Bool ?? false
        hours = RunnerHours(snapshot["schedule"] as? String ?? "off")
    }

    // A periodic refresh may include settings from CLI or from another operator.
    // Keep local edits and let untouched controls reflect the latest saved values.
    func merging(_ next: Self, previous: Self) -> Self {
        var result = self
        if cpu == previous.cpu { result.cpu = next.cpu }
        if memoryMiB == previous.memoryMiB { result.memoryMiB = next.memoryMiB }
        if ac == previous.ac { result.ac = next.ac }
        if slots == previous.slots { result.slots = next.slots }
        if idle == previous.idle { result.idle = next.idle }
        if hours == previous.hours { result.hours = next.hours }
        return result
    }
}

private struct RunnerResources: View {
    @ObservedObject var model: NativePanelModel
    @State private var draft = RunnerPolicy([:])
    @State private var base: RunnerPolicy?
    private var saved: RunnerPolicy? {
        model.status["reserve_cpu"] == nil ? nil : RunnerPolicy(model.status)
    }
    private var cpuMax: Int { model.status["total_cpu"] as? Int ?? 0 }
    private var memoryMax: Int { model.status["total_memory_mib"] as? Int ?? 0 }
    private func t(_ en: String, _ zh: String) -> String { model.t(en, zh) }
    private var valid: Bool {
        (0...max(0, cpuMax)).contains(draft.cpu) && (0...max(0, memoryMax)).contains(draft.memoryMiB)
            && (draft.hours.days == "off" || draft.hours.startMinutes != draft.hours.endMinutes)
    }

    var body: some View {
        Form {
            if model.status["capacity_known"] as? Bool == true {
                Section {
                    LabeledContent {
                        HStack {
                            TextField("CPU", value: $draft.cpu, format: .number)
                                .labelsHidden().frame(width: 54)
                            Stepper(t("Reserved CPU cores", "保留 CPU 核数"), value: $draft.cpu, in: 0...max(0, cpuMax))
                                .labelsHidden()
                        }
                    } label: { Label(t("CPU cores", "CPU 核数"), systemImage: "cpu") }
                    LabeledContent {
                        HStack {
                            TextField("GiB", value: Binding(
                                get: { Double(draft.memoryMiB) / 1024 },
                                set: { value in
                                    guard value.isFinite, value >= 0, value <= Double(memoryMax) / 1024 else { return }
                                    draft.memoryMiB = Int((value * 1024).rounded())
                                }), format: .number.precision(.fractionLength(0...5)))
                                .labelsHidden().frame(width: 70)
                            Text("GiB").foregroundStyle(.secondary)
                            Stepper(t("Reserved memory", "保留内存")) {
                                draft.memoryMiB = min(memoryMax, draft.memoryMiB + 512)
                            } onDecrement: {
                                draft.memoryMiB = max(0, draft.memoryMiB - 512)
                            }
                            .labelsHidden()
                        }
                    } label: { Label(t("Memory", "内存"), systemImage: "memorychip") }
                    Stepper(value: $draft.slots, in: 1...4) {
                        LabeledContent(t("Maximum parallel VMs", "并发虚拟机上限"), value: String(draft.slots))
                    }
                    Text(t("All teams share this limit and the available CPU and memory. Lowering it lets active jobs finish.",
                           "所有团队共用并发上限和可用的 CPU、内存。调低上限时，已有任务会继续运行。")).font(.callout).foregroundStyle(.secondary)
                } header: {
                    Text(t("Reserve for this Mac", "为这台 Mac 保留"))
                } footer: {
                    Text(t("This Mac has \(cpuMax) CPU cores and \(RunnerSize.gib(memoryMax)) GiB of memory. The next job can use the remaining available capacity.", "这台 Mac 共有 \(cpuMax) 个 CPU 核和 \(RunnerSize.gib(memoryMax)) GiB 内存。下一个任务可使用剩余的可用资源。"))
                }
                Section(t("Start new jobs", "接收新任务")) {
                    Toggle(t("Only on external power", "仅在接通电源时"), isOn: $draft.ac)
                    Toggle(t("Only after 15 minutes of inactivity", "仅在电脑连续空闲 15 分钟后"), isOn: $draft.idle)
                    Picker(t("Sharing hours", "共享时段"), selection: $draft.hours.days) {
                        Text(t("Any time", "全天")).tag("off")
                        Text(t("Daily", "每天")).tag("daily")
                        Text(t("Weekdays", "工作日")).tag("weekdays")
                    }
                    if draft.hours.days != "off" {
                        DatePicker(t("From", "开始"), selection: time($draft.hours.startMinutes), displayedComponents: .hourAndMinute)
                        DatePicker(t("Until", "结束"), selection: time($draft.hours.endMinutes), displayedComponents: .hourAndMinute)
                        if draft.hours.startMinutes == draft.hours.endMinutes {
                            Text(t("Choose different start and end times.", "开始与结束时间须不同。")).foregroundStyle(.red)
                        } else if draft.hours.endMinutes < draft.hours.startMinutes {
                            Text(t("The window ends the following day.", "共享时段将在次日结束。")).foregroundStyle(.secondary)
                        }
                    }
                }
                .toggleStyle(.switch)
                HStack {
                    Spacer()
                    Button(t("Revert", "还原")) { if let saved { draft = saved } }
                    Button(t("Save changes", "保存更改")) {
                        var fields = ["cpu": String(draft.cpu), "memory_mib": String(draft.memoryMiB)]
                        if draft.ac != saved?.ac { fields["only_on_ac"] = String(draft.ac) }
                        if draft.slots != saved?.slots { fields["max_runners"] = String(draft.slots) }
                        if draft.idle != saved?.idle { fields["idle_only"] = String(draft.idle) }
                        if draft.hours != saved?.hours { fields["schedule"] = draft.hours.schedule }
                        model.perform("reserve", fields)
                    }.buttonStyle(.borderedProminent).disabled(!valid)
                }.disabled(draft == saved || model.busy)
            } else {
                Text(t("Mac capacity is unavailable.", "暂时无法读取本机容量。"))
                Button(t("Refresh", "刷新")) { model.refresh() }
            }
        }
        .formStyle(.grouped)
        .onChange(of: saved, initial: true) { _, current in
            guard let current else { return }
            draft = base.map { draft.merging(current, previous: $0) } ?? current
            base = current
        }
    }

    // Keep a wall-clock time, independent of the date on which the settings open.
    private func time(_ minutes: Binding<Int>) -> Binding<Date> {
        Binding {
            var components = DateComponents()
            components.year = 2001
            components.month = 1
            components.day = 15
            components.hour = minutes.wrappedValue / 60
            components.minute = minutes.wrappedValue % 60
            return Calendar(identifier: .gregorian).date(from: components) ?? Date()
        } set: { date in
            let parts = Calendar(identifier: .gregorian).dateComponents([.hour, .minute], from: date)
            minutes.wrappedValue = (parts.hour ?? 0) * 60 + (parts.minute ?? 0)
        }
    }
}

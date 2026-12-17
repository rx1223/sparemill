import AppKit
import Network
import SwiftUI

// Shared by the overview and menu. Only local VM counters cross this boundary.
struct LocalRunnerActivity {
    let stage: String
    let running: Int
    let limit: Int
    let started: Date?
    let allocation: String?
    let warmVMs: Int
    let warmReady: Int
    let warmError: String

    init?(_ value: Any?, now: Date = Date()) {
        guard let data = value as? [String: Any], let count = data["running_count"] as? Int else { return nil }
        stage = data["stage"] as? String ?? "idle"
        running = max(0, count)
        limit = max(1, data["max_runners"] as? Int ?? 1)
        warmVMs = max(0, data["warm_vms"] as? Int ?? 0)
        warmReady = min(warmVMs, max(0, data["warm_ready"] as? Int ?? 0))
        warmError = data["warm_error"] as? String ?? ""
        let elapsed = max(0, data["elapsed_seconds"] as? Int ?? 0)
        started = running > 0
            ? (RunnerDate.parse(data["started_at"] as? String ?? "") ?? now.addingTimeInterval(-Double(elapsed)))
            : nil
        if let cpu = data["allocated_cpu"] as? Int, cpu > 0,
           let memory = data["allocated_memory_mib"] as? Int, memory > 0 {
            allocation = "\(cpu) vCPU · \(RunnerSize.gib(memory)) GiB"
        } else { allocation = nil }
    }

    var count: String { "\(running) / \(limit)" }

    func summary(chinese: Bool) -> String {
        chinese ? "运行中 \(running) 台 · 上限 \(limit) 台" : "\(running) running · \(limit) maximum"
    }

    func warmSummary(chinese: Bool) -> String? {
        guard warmVMs > 0 || !warmError.isEmpty else { return nil }
        return chinese ? "\(warmReady) 台就绪 · \(warmVMs - warmReady) 台准备中"
            : "\(warmReady) ready · \(warmVMs - warmReady) preparing"
    }

    func duration(at now: Date) -> String {
        guard let started else { return "—" }
        let seconds = max(0, Int(now.timeIntervalSince(started)))
        return String(format: "%02d:%02d:%02d", seconds / 3600, seconds / 60 % 60, seconds % 60)
    }
}

// Bind a repair to the row the user opened, even if another client changes
// the primary connection while this sheet is up.
struct RunnerRepairTarget {
    let id: String
    let address: String
    let selected: Bool

    init(_ item: NativeConnection) {
        id = item.id
        address = item.name
        selected = item.selected
    }

    func resolve(in connections: [NativeConnection]) -> NativeConnection? {
        connections.first { $0.id == id && $0.name == address && $0.selected == selected && !$0.draining }
    }

    func fields(in connections: [NativeConnection], macPaused: Bool, sharing: Bool) -> [String: String]? {
        guard let item = resolve(in: connections), !item.busy, macPaused || (sharing && item.paused) else { return nil }
        return ["connection_id": id, "repair_primary": String(selected)]
    }
}

// The service can allow both start and pause while retrying a login. A
// pending resume needs one-shot controls, never the regular start button.
fileprivate struct RunnerSharingActions {
    let resuming: Bool
    let canPair: Bool
    let sharingEnabled: Bool
    let timedPauses: Bool

    init(_ snapshot: [String: Any], hasEnabledTeam: Bool) {
        resuming = snapshot["resume_pending"] as? Bool == true
        let scheduled = !(snapshot["resume_at"] as? String ?? "").isEmpty
        let canSetTimer = snapshot["can_set_timer"] as? Bool == true
        canPair = !resuming && !scheduled && snapshot["state"] as? String == "paused"
        sharingEnabled = !resuming && !scheduled && (snapshot["can_pause"] as? Bool == true || canSetTimer)
        timedPauses = sharingEnabled && hasEnabledTeam && canSetTimer
    }
}

// Service-generated counts exclude paused teams and never contain job metadata.
fileprivate struct RunnerHealth {
    let unreachable: Int
    let denied: Int
    let diskBlocked: Bool
    let cleanup: String
    let retryAt: Date?
    let attempt: Int
    let limit: Int

    init(_ snapshot: [String: Any]) {
        let data = snapshot["health"] as? [String: Any] ?? [:]
        unreachable = data["unreachable"] as? Int ?? 0
        denied = data["denied"] as? Int ?? 0
        diskBlocked = data["disk_blocked"] as? Bool == true
        cleanup = data["cleanup"] as? String ?? ""
        attempt = data["retry_number"] as? Int ?? 0
        limit = data["retry_limit"] as? Int ?? 0
        retryAt = cleanup == "scheduled" && attempt > 0 && attempt <= limit
            ? RunnerDate.parse(data["retry_at"] as? String ?? "") : nil
    }

    var connectionIssue: Bool { unreachable > 0 || denied > 0 }
    var needsAttention: Bool { connectionIssue || diskBlocked || !cleanup.isEmpty }
}

struct NativeRunnerView: View {
    @ObservedObject var model: NativePanelModel
    let section: NativeSection

    @State private var invitation = ""
    @FocusState private var invitationFocused: Bool
    @State private var showPairing = false
    @State private var repair: RunnerRepairTarget?
    @State private var showPairingOptions = false
    @State private var copiedDiagnostics = false
    @State private var checkingConnections = false
    @State private var pasteFailed = false
    @State private var confirmReplacement = false
    @State private var showLoginHint = false

    private func t(_ en: String, _ zh: String) -> String { model.t(en, zh) }
    private func string(_ key: String) -> String { model.status[key] as? String ?? "" }
    private func flag(_ key: String) -> Bool { model.status[key] as? Bool ?? false }
    private var paired: Bool { flag("paired") }
    private var activity: String { string("activity") }
    private var localActivity: LocalRunnerActivity? {
        model.disconnected ? nil : LocalRunnerActivity(model.status["local_activity"])
    }
    private var state: String { string("state") }
    private var health: RunnerHealth { RunnerHealth(model.status) }
    private var needsInvitation: Bool { string("coordinator_state") == "access_denied" }
    private var actions: RunnerSharingActions { RunnerSharingActions(model.status, hasEnabledTeam: !enabled.isEmpty) }
    private var resuming: Bool { actions.resuming }
    private var canPair: Bool { actions.canPair }
    private var sharingEnabled: Bool { actions.sharingEnabled }
    private var enabled: [NativeConnection] { model.connections.filter { !$0.paused && !$0.draining } }
    private var offline: Bool {
        !enabled.isEmpty && enabled.allSatisfy {
            ["unreachable", "unexpected_response", "access_denied"].contains($0.record["coordinator_state"] as? String ?? "")
        }
    }
    private var runtimeMissing: Bool { string("multipass_state") == "missing" }
    private var runtimeBlocked: Bool { ["missing", "access_denied", "unavailable"].contains(string("multipass_state")) }
    private var primary: NativeConnection? { model.connections.first(where: { $0.selected }) }
    private var canAdd: Bool { canPair || sharingEnabled }

    var body: some View {
        Group {
            if model.status["state"] == nil {
                ProgressView(t("Connecting to Runner…", "正在连接共享端…"))
                    .frame(maxWidth: .infinity, maxHeight: .infinity)
            } else if section == .resources {
                RunnerResources(model: model, edits: model.runnerEdits)
            } else {
                Form {
                    if section == .connection {
                        connection
                    } else if paired || flag("can_recover") || state == "recovering" {
                        sharing
                        RunnerCapacitySection(model: model)
                    } else {
                        joinTeam
                    }
                }
                .formStyle(.grouped)
            }
        }
        .disabled(model.busy)
        .sheet(isPresented: $showPairing, onDismiss: clearPairingDraft) {
            VStack(alignment: .leading, spacing: 0) {
                HStack {
                    Text(repair == nil ? t("Add Coordinator", "添加管理端") : t("Pair again", "重新配对")).font(.title2.bold())
                    Spacer()
                    Button(t("Cancel", "取消")) { showPairing = false }.disabled(model.performingAction)
                        .keyboardShortcut(.cancelAction)
                }
                .padding()
                Divider()
                if model.disconnected {
                    HStack {
                        Text(t("Reconnecting to the local service…", "正在重新连接本机服务…"))
                        Spacer()
                        Button(t("Try Again", "立即重试")) { model.refresh(manual: true) }
                            .disabled(model.refreshing || model.performingAction)
                    }.padding()
                }
                if !model.errorMessage.isEmpty {
                    Label(model.errorMessage, systemImage: "exclamationmark.triangle")
                        .foregroundStyle(.orange).padding(.horizontal)
                }
                Form { pairingForm }.formStyle(.grouped).disabled(model.busy)
            }
            .frame(width: 522, height: 472)
            .interactiveDismissDisabled(model.performingAction)
            .confirmationDialog(t("Replace this team connection?", "替换此团队连接？"), isPresented: $confirmReplacement, titleVisibility: .visible) {
                Button(t("Replace pairing", "替换配对"), role: .destructive) { pair(andStart: false) }
                Button(t("Cancel", "取消"), role: .cancel) {}
            } message: {
                Text(t("Replace \(repair?.address ?? "") with \(input.address)? This turns off Share at Login. To keep both, cancel and choose Add Coordinator.",
                       "用 \(input.address) 替换 \(repair?.address ?? "")？这会关闭「登录后自动共享」。若要保留两个连接，请取消并选择「添加管理端」。"))
            }
        }
        .onChange(of: model.resultRevision) { _, _ in
            if model.lastCommand == "pair" {
                clearPairingDraft()
                showPairing = false
                model.navigate(model.connections.count > 1 ? .connection : .overview)
            }
        }
        .task(id: copiedDiagnostics) {
            guard copiedDiagnostics else { return }
            try? await Task.sleep(for: .seconds(3))
            if !Task.isCancelled { copiedDiagnostics = false }
        }
        .task(id: checkingConnections) {
            guard checkingConnections else { return }
            try? await Task.sleep(for: .seconds(5))
            if !Task.isCancelled {
                checkingConnections = false
                model.refresh()
            }
        }
        .onChange(of: model.connections.map { $0.record["last_heartbeat"] as? String }) { _, _ in
            checkingConnections = false
        }
        .onChange(of: paired) { _, connected in
            clearPairingDraft()
            showPairing = false
            if !connected { model.navigate(.connection) }
        }
        .onChange(of: model.pairingHasSecret) { _, present in
            if !present { invitation = "" }
        }
        .onChange(of: flag("share_at_login")) { before, after in
            showLoginHint = before && !after && model.lastCommand == "pause"
        }
    }

    private var joinTeam: some View {
        Section(t("Join a team", "加入团队")) {
            if flag("capacity_known") {
                let saved = RunnerPolicy(model.status)
                let limit = RunnerSize.limit(totalCPU: model.status["total_cpu"] as? Int ?? 0,
                                             totalMemory: model.status["total_memory_mib"] as? Int ?? 0,
                                             reservedCPU: saved.cpu, reservedMemory: saved.memoryMiB)
                LabeledContent(t("Sharing limit", "共享上限"), value: limit)
                LabeledContent(t("Maximum parallel VMs", "并发虚拟机上限"), value: String(saved.slots))
            }
            Text(t("Use an invitation from your administrator. You choose when to start sharing.",
                   "请使用管理员提供的邀请。你可以选择何时开始共享。"))
                .foregroundStyle(.secondary)
            HStack {
                Button(t("Join team…", "加入团队…")) { model.navigate(.connection) }
                    .buttonStyle(.borderedProminent)
                Button(NativeSection.resources.title(model.chinese) + "…") { model.navigate(.resources) }
            }
        }
    }

    private var statusPresentation: (String, String, Color) {
        if model.disconnected { return (t("Reconnecting…", "正在重新连接…"), "arrow.triangle.2.circlepath", .secondary) }
        if state == "recovering" { return (t("Checking VM cleanup", "正在检查虚拟机回收状态"), "arrow.triangle.2.circlepath", .accentColor) }
        if health.retryAt != nil { return (t("Waiting to retry cleanup", "等待自动重试回收"), "clock.arrow.circlepath", .orange) }
        if resuming {
            return (t("Waiting to resume sharing", "等待恢复共享"), "clock.arrow.circlepath", .orange)
        }
        if localActivity?.stage == "cleaning" {
            return (t("Cleaning up the VM", "正在回收虚拟机"), "arrow.triangle.2.circlepath", .accentColor)
        }
        if localActivity?.stage == "preparing" {
            return (t("Preparing the VM", "正在准备虚拟机"), "gearshape.2.fill", .accentColor)
        }
        if state == "draining" {
            return (t("Finishing active jobs before pausing", "任务结束后暂停共享"), "hourglass", .orange)
        }
        if activity == "waiting_for_job" || activity == "connecting" {
            if offline {
                return (t("No Coordinator connected", "未连上任何管理端"), "network.slash", .orange)
            }
            if !enabled.contains(where: { $0.record["coordinator_state"] as? String == "connected" }) {
                return (t("Connecting to Coordinator", "正在连接管理端"), "arrow.triangle.2.circlepath", .secondary)
            }
        }
        if state == "paused", enabled.isEmpty {
            return (t("All teams paused", "全部团队已暂停"), "pause.circle.fill", .secondary)
        }
        switch activity {
        case "working": return (t("Runner active", "Runner 运行中"), "cpu.fill", .accentColor)
        case "waiting_for_job": return (t("Ready for a job", "正在等待任务"), "checkmark.circle.fill", .green)
        case "waiting_for_connection": return (t("All teams paused", "全部团队已暂停"), "pause.circle.fill", .secondary)
        case "waiting_for_power": return (t("Waiting for power", "等待接通电源"), "powerplug.fill", .orange)
        case "waiting_for_idle": return (t("Waiting for the Mac to be idle", "等待 Mac 空闲"), "moon.fill", .orange)
        case "waiting_for_disk": return (t("Waiting for disk space", "等待磁盘空间"), "internaldrive.fill", .orange)
        case "waiting_for_schedule": return (t("Outside sharing hours", "尚未到共享时段"), "clock.fill", .secondary)
        case "waiting_for_load": return (t("Smart Sharing is holding new jobs", "智能共享正在暂缓接单"), "gauge.with.dots.needle.50percent", .orange)
        case "waiting_for_capacity": return (t("Waiting for available resources", "等待可用资源"), "memorychip.fill", .orange)
        case "cleaning", "recovering": return (t("Cleaning up the VM", "正在回收虚拟机"), "arrow.triangle.2.circlepath", .accentColor)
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
                if flag("can_recover") {
                    Button(t("Retry cleanup", "重试回收")) { model.perform("recover") }
                } else if !resuming && flag("can_start") {
                    Button(string("resume_at").isEmpty ? t("Start sharing", "开始共享") : t("Resume now", "立即恢复")) { model.perform("start") }.buttonStyle(.borderedProminent)
                } else if sharingEnabled {
                    pauseControl
                }
            }.padding(.vertical, 5)
            if resuming { pendingResume }
            if let local = localActivity {
                LabeledContent {
                    Text(local.summary(chinese: model.chinese)).monospacedDigit().fontWeight(.medium)
                } label: { Label(t("Runners on this Mac", "本机 Runner"), systemImage: "desktopcomputer") }
                if let start = local.started {
                    LabeledContent {
                        TimelineView(.periodic(from: start, by: 1)) { context in
                            Text(local.duration(at: context.date)).monospacedDigit()
                        }
                    } label: { Label(local.running > 1 ? t("Longest elapsed time", "最长运行时间") : t("Elapsed time", "已运行时间"), systemImage: "timer") }
                    .help(t("Includes time waiting for GitHub after the temporary runner starts.", "从临时 Runner 启动时计时，包括等待 GitHub 分配的时间。"))
                }
                if let summary = local.warmSummary(chinese: model.chinese) {
                    LabeledContent {
                        Text(summary).monospacedDigit()
                    } label: { Label(t("Warm Pool", "预热池"), systemImage: "flame") }
                }
                if local.warmError == "image" {
                    Label(t("The VM image could not be prepared. Runner can still start jobs on demand.",
                            "预热镜像准备失败。Runner 仍可按需启动任务。"), systemImage: "exclamationmark.triangle")
                        .font(.callout).foregroundStyle(.orange)
                } else if local.warmError == "capacity" {
                    Text(t("Warm Pool is waiting for shared resources to become available.", "预热池正在等待可用共享资源。"))
                        .font(.callout).foregroundStyle(.secondary)
                }
                if let allocation = local.allocation {
                    LabeledContent {
                        Text(allocation).monospacedDigit()
                    } label: { Label(local.limit > 1 ? t("Total VM allocation", "虚拟机分配总量") : t("Allocated to VM", "已分配给虚拟机"), systemImage: "cpu") }
                }
            }
            if !model.disconnected { healthActions }
            if !resuming && !model.disconnected && !offline && localActivity?.started == nil &&
                !["waiting_for_job", "waiting_for_connection"].contains(activity) && !string("message").isEmpty {
                Text(string("message")).font(.callout).foregroundStyle(.secondary).textSelection(.enabled)
            }
            if !resuming && !needsInvitation && (primary?.paused != true) && !string("next_action").isEmpty && string("next_action") != string("message") {
                Text(string("next_action")).font(.callout).foregroundStyle(.secondary)
            }
            if let resume = RunnerDate.parse(string("resume_at")) {
                LabeledContent(t("Resumes", "恢复时间")) { Text(resume.formatted(date: .abbreviated, time: .shortened)) }
                cancelTimer
            }
            loginHint
        }
        if paired && (model.connections.count > 1 || enabled.isEmpty || offline || needsInvitation || health.connectionIssue) {
            Section(t("Team connections", "团队连接")) {
                let connections = model.connections
                let enabled = connections.filter { !$0.paused && !$0.draining }.count
                LabeledContent(t("Enabled", "已启用"), value: "\(enabled) / \(connections.count)")
                if let primary {
                    LabeledContent(t("Primary Coordinator", "主连接管理端"), value: primary.name)
                }
                if health.denied > 0 {
                    Label(t("Access denied · \(health.denied). Ask your administrator for a fresh invitation to repair each affected team.",
                            "有 \(health.denied) 个团队拒绝访问。请向管理员索取对应团队的新邀请，单独重新配对。"),
                          systemImage: "lock.trianglebadge.exclamationmark").foregroundStyle(.orange)
                } else if needsInvitation && primary?.paused != true {
                    Label(t("The primary Coordinator needs a new invitation.", "主连接需要新邀请。"), systemImage: "exclamationmark.triangle")
                        .foregroundStyle(.orange)
                }
                if health.unreachable > 0 {
                    Label(t("Unreachable · \(health.unreachable). Runner checks again automatically.",
                            "有 \(health.unreachable) 个团队暂时无法连接。共享端会自动重试。"),
                          systemImage: "network.slash").foregroundStyle(.orange)
                }
                HStack {
                    Button(t("Manage connections…", "管理连接…")) { model.navigate(.connection) }
                    if offline || health.unreachable > 0 { checkConnections }
                }
            }
        }
    }

    @ViewBuilder private var healthActions: some View {
        let current = health
        if let next = current.retryAt {
            LabeledContent {
                TimelineView(.periodic(from: Date(), by: 1)) { context in
                    let seconds = max(0, Int(ceil(next.timeIntervalSince(context.date))))
                    Text(seconds == 0 ? t("Retrying…", "正在重试…") : t("In \(seconds) s", "\(seconds) 秒后"))
                        .monospacedDigit()
                }
            } label: {
                Label(t("Automatic cleanup retry \(current.attempt) of \(current.limit)",
                        "自动重试回收 · 第 \(current.attempt) 次，共 \(current.limit) 次"), systemImage: "arrow.clockwise")
            }
        } else if current.cleanup == "manual" {
            Text(t("Automatic cleanup has stopped. Check Multipass and retry cleanup before sharing.",
                   "自动回收暂已停止。请检查 Multipass，重试回收成功后再共享。"))
                .font(.callout).foregroundStyle(.secondary)
        }
        if (runtimeBlocked && state == "paused") || flag("can_recover") {
            Button { model.navigate(.connection) } label: {
                Label(t("Check Multipass setup…", "检查 Multipass 设置…"), systemImage: "wrench.and.screwdriver")
            }
        }
        // The capacity panel already explains storage when sharing is on.
        if current.diskBlocked && flag("smart_sharing") && model.status["sharing"] == nil {
            Label(t("Check free space on the Multipass volume before starting a VM.",
                    "虚拟机存储空间不足，请先检查 Multipass 存储卷。"), systemImage: "internaldrive")
                .foregroundStyle(.orange)
        }
    }

    private var pendingResume: some View {
        VStack(alignment: .leading, spacing: 8) {
            if flag("can_recover") || state == "recovering" {
                Text(t("Sharing will wait for VM cleanup.", "共享会等到虚拟机回收完成后再恢复。"))
            } else if let retryAt = RunnerDate.parse(string("resume_retry_at")) {
                TimelineView(.periodic(from: Date(), by: 1)) { context in
                    let seconds = max(0, Int(ceil(retryAt.timeIntervalSince(context.date))))
                    Text(seconds == 0 ? t("Retrying automatically…", "正在自动重试…") :
                        t("Automatic retry in \(seconds) s", "\(seconds) 秒后自动重试")).monospacedDigit()
                }
            } else {
                Text(t("Sharing will resume automatically when ready.", "准备就绪后将自动恢复共享。"))
            }
            if !string("resume_reason").isEmpty {
                Text(string("resume_reason")).foregroundStyle(.secondary).textSelection(.enabled)
            }
            HStack {
                Button(t("Retry now", "立即重试")) { model.perform("retry-resume") }
                    .disabled(!flag("can_start"))
                Button(t("Cancel this resume", "取消本次恢复")) { model.perform("cancel-resume") }
                    .disabled(!flag("can_pause"))
            }
        }
    }

    private var cancelTimer: some View {
        Button(flag("share_at_login")
               ? t("Stay paused and turn off Share at Login", "保持暂停，并关闭登录后自动共享")
               : t("Cancel timer and stay paused", "取消定时恢复并保持暂停")) { model.perform("pause") }
            .disabled(!flag("can_pause"))
    }

    @ViewBuilder private var loginHint: some View {
        if showLoginHint && !flag("share_at_login") {
            HStack {
                Text(t("Share at Login is off.", "登录后自动共享已关闭。"))
                Button(t("Open login settings…", "查看登录设置…")) { model.navigate(.general) }
            }
        }
    }

    @ViewBuilder private var pauseControl: some View {
        if actions.timedPauses {
            Menu(t("Pause sharing", "暂停共享")) {
                Button(t("For 15 minutes", "暂停 15 分钟")) { model.perform("pause", ["for": "15m"]) }
                Button(t("For one hour", "暂停一小时")) { model.perform("pause", ["for": "1h"]) }
                Button(t("Until tomorrow at 9 AM", "暂停到明早 9 点")) { model.perform("pause", ["until": "tomorrow"]) }
                Divider()
                Button(flag("share_at_login")
                       ? t("Pause indefinitely and turn off Share at Login", "暂停到手动恢复，并关闭登录后自动共享")
                       : t("Until I resume", "暂停到手动恢复")) { model.perform("pause") }
            }
            .fixedSize()
        } else if flag("can_pause") {
            Button(flag("share_at_login")
                   ? t("Pause Mac and turn off Share at Login", "暂停本机并关闭登录后自动共享")
                   : t("Pause this Mac", "暂停本机共享")) { model.perform("pause") }
        }
    }

    private var checkConnections: some View {
        Button {
            checkingConnections = true
            model.perform("check-connections")
        } label: {
            Label(checkingConnections ? t("Checking…", "检查中…") : t("Check connections", "检查连接"),
                  systemImage: "arrow.clockwise")
        }
        .disabled(checkingConnections)
        .help(t("Contact all paired Coordinators now. No running jobs will be interrupted.",
                "立即联系所有已配对的管理端，不影响正在执行的任务。"))
    }

    private var input: RunnerInvitation {
        RunnerInvitation(invitation, fallback: model.pairAddress)
    }
    private var invitationHint: String? {
        if pasteFailed { return t("No invitation text on the clipboard.", "剪贴板中没有邀请文本。") }
        if model.pairDeviceName.trimmingCharacters(in: .whitespacesAndNewlines).utf8.count > 100 {
            return t("Use a shorter device name (up to 100 bytes).", "请缩短设备名称，最多 100 字节。")
        }
        switch input.issue {
        case .empty, .none: return nil
        case .needsAddress:
            return t("Only have a code? Enter the Coordinator address under Connection options.", "只有配对码？在「连接选项」中填写管理端地址。")
        case .missingCode:
            return t("This is an address. Paste the complete invitation including the pairing code.", "这是管理端地址。请粘贴包含配对码的完整邀请。")
        case .invalidAddress:
            return t("Use an HTTPS address with no path, such as https://ci.example.com.", "请使用不带路径的 HTTPS 地址，如 https://ci.example.com。")
        case .invalid:
            return t("Paste one invitation with the address and code. Remove any extra words.", "只粘贴一份邀请，保留地址和配对码，移除其他文字。")
        }
    }
    private var maySubmit: Bool {
        guard input.issue == nil && invitationHint == nil else { return false }
        if let repair {
            return repair.fields(in: model.connections, macPaused: canPair, sharing: sharingEnabled) != nil
        }
        return !paired || canAdd
    }

    // A later code-only invitation must never inherit a previous team's URL.
    private func clearPairingDraft() {
        invitation = ""
        model.pairingHasSecret = false
        repair = nil
        pasteFailed = false
        confirmReplacement = false
        model.pairDeviceName = ""
        model.pairAddress = ""
        showPairingOptions = false
    }

    private func openPairing(repair: NativeConnection? = nil) {
        invitation = ""
        pasteFailed = false
        self.repair = repair.map(RunnerRepairTarget.init)
        model.pairAddress = repair?.name ?? ""
        model.pairDeviceName = repair?.record["name"] as? String ?? string("name")
        model.errorMessage = ""
        showPairingOptions = false
        showPairing = true
    }
    private func pair(andStart: Bool) {
        guard maySubmit else { return }
        var fields = [
            "url": input.address, "code": input.code,
            "name": model.pairDeviceName,
            "share": andStart ? "start" : ""
        ]
        if let repair {
            guard let target = repair.fields(in: model.connections, macPaused: canPair, sharing: sharingEnabled) else { return }
            fields.merge(target) { _, new in new }
        } else {
            fields["add"] = "true"
        }
        model.perform("pair", fields)
    }

    @ViewBuilder private func repairInstructions(_ target: RunnerRepairTarget) -> some View {
        LabeledContent(t("Team to repair", "重新配对的团队"), value: target.address)
        if let item = target.resolve(in: model.connections) {
            if sharingEnabled && !item.paused {
                Text(t("Pause only this team before pairing again. Other teams can still run jobs.",
                       "重新配对前只需暂停这个团队。其他团队仍可接单。"))
                Button(t("Pause this team", "暂停此团队")) { model.connectionAction("pause", item) }
            } else if item.busy || state == "draining" {
                Text(t("Waiting for this team’s jobs and cleanup to finish…", "正在等待该团队的任务和清理完成…"))
            } else if !canAdd {
                Text(t("Sharing changed. Close this sheet and check Overview before pairing again.",
                       "共享状态已变化，请关闭窗口并在概览核对后重新配对。"))
            } else if item.paused {
                Text(t("This team will stay paused. Choose Resume when ready.", "此团队将保持暂停。准备好后，点「恢复」。"))
                    .foregroundStyle(.secondary)
            }
        } else {
            Label(t("The target connection changed. Close this sheet and choose the team again.",
                    "目标连接已更改，请关闭窗口后重新选择团队。"), systemImage: "exclamationmark.triangle")
        }
    }

    @ViewBuilder private var pairingForm: some View {
        Section {
            if let repair {
                repairInstructions(repair)
            } else if paired {
                Text(t("Existing teams stay connected. The new team shares this Mac’s resource limits and schedule.",
                       "保留现有连接。新团队与其他团队共用本机资源上限和共享时段。"))
                if flag("can_pause") {
                    Text(t("This Mac is sharing. The new team can send jobs immediately.", "本机正在共享，新团队可立即派发任务。"))
                        .foregroundStyle(.secondary)
                }
            }
            SecureField(t("Team invitation", "团队邀请"), text: Binding(get: { invitation }, set: setInvitation),
                        prompt: Text(t("Paste the invitation from your administrator", "粘贴管理员发来的邀请")))
                .focused($invitationFocused)
                .onAppear {
                    invitationFocused = true
                    if !paired && (!model.pairDeviceName.isEmpty || !model.pairAddress.isEmpty) { showPairingOptions = true }
                }
            HStack {
                Button {
                    guard let value = NSPasteboard.general.string(forType: .string),
                          !value.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty else {
                        pasteFailed = true
                        return
                    }
                    setInvitation(value.split(whereSeparator: { $0.isWhitespace }).joined(separator: " "))
                } label: { Label(t("Paste invitation", "粘贴邀请"), systemImage: "doc.on.clipboard") }
                if let host = input.host {
                    Spacer()
                    Text(host).foregroundStyle(.secondary).textSelection(.enabled)
                }
            }
            if let invitationHint {
                Label(invitationHint, systemImage: "info.circle")
                    .foregroundStyle(.secondary).font(.callout).fixedSize(horizontal: false, vertical: true)
            }
            DisclosureGroup(t("Connection options", "连接选项"), isExpanded: $showPairingOptions) {
                TextField(t("Device name", "设备名称"), text: $model.pairDeviceName,
                          prompt: Text(repair?.resolve(in: model.connections)?.record["name"] as? String ?? string("name")))
                if !input.includesAddress {
                    TextField(t("Coordinator address", "管理端地址"), text: $model.pairAddress, prompt: Text("https://…"))
                }
                if input.includesAddress && input.host != nil {
                    LabeledContent(t("Address in invitation", "邀请内的地址"), value: input.address)
                }
            }
            HStack {
                Spacer()
                if !paired && !runtimeMissing { Button(t("Pair only", "仅配对")) { pair(andStart: false) } }
                Button(paired ? (repair == nil ? t("Add Coordinator", "添加管理端") : t("Pair again", "重新配对")) : (runtimeMissing ? t("Pair only", "仅配对") : t("Pair and start sharing", "配对并开始共享"))) {
                    if let repair, !input.matches(repair.address) {
                        confirmReplacement = true
                    } else { pair(andStart: !paired && !runtimeMissing) }
                }.buttonStyle(.borderedProminent)
            }
            .disabled(!maySubmit)
        } header: {
            Label(t("Team invitation", "团队邀请"), systemImage: "person.2")
        } footer: {
            Text(t("Connect to your company network or VPN before pairing.", "配对前请先连接公司内网或 VPN。"))
        }
    }

    private func setInvitation(_ text: String) {
        invitation = text
        model.pairingHasSecret = !text.isEmpty
        pasteFailed = false
        model.errorMessage = ""
        if input.issue == .needsAddress { showPairingOptions = true }
    }

    @ViewBuilder private var connection: some View {
        if paired {
            Section {
                ForEach(model.connections) { item in
                    teamRow(item)
                }
                HStack {
                    Button { openPairing() } label: { Label(t("Add Coordinator…", "添加管理端…"), systemImage: "plus") }
                        .disabled(!canAdd)
                    checkConnections
                }
                if resuming {
                    pendingResume
                } else if let resume = RunnerDate.parse(string("resume_at")) {
                    LabeledContent(t("Sharing resumes", "恢复共享"), value: resume.formatted(date: .abbreviated, time: .shortened))
                    if flag("can_start") {
                        Button(t("Resume now", "立即恢复")) { model.perform("start") }
                    }
                    Text(t("Cancel the timer before adding or replacing a pairing.", "添加或替换配对前，请先取消定时恢复。"))
                        .foregroundStyle(.secondary)
                    cancelTimer
                } else if canPair && !enabled.isEmpty {
                    LabeledContent(t("Sharing paused on this Mac", "本机已暂停共享")) {
                        Button(t("Start sharing", "开始共享")) { model.perform("start") }.disabled(!flag("can_start"))
                    }
                } else if sharingEnabled {
                    LabeledContent(t("All teams", "所有团队")) { pauseControl }
                }
                loginHint
                if enabled.isEmpty {
                    Text(t("Resume a team above to allow jobs from that Coordinator.", "先在上方恢复一个团队，才能接收该管理端的任务。"))
                        .foregroundStyle(.secondary)
                } else if state == "draining" {
                    Text(t("Finish active jobs and cleanup before pairing again.", "任务及清理完成后即可重新配对。")).foregroundStyle(.secondary)
                }
            } header: {
                Text(t("Coordinators", "管理端"))
            } footer: {
                Text(t("All enabled teams share one CPU and memory budget. All VMs count toward one concurrency limit.",
                       "所有已启用的团队共用一份 CPU 和内存额度。所有虚拟机共用一个并发上限。"))
            }
        } else { pairingForm }
        runtime
        diagnostics
    }

    private func teamRow(_ item: NativeConnection) -> some View {
        VStack(alignment: .leading, spacing: 6) {
            NativeConnectionRow(model: model, item: item, details: connectionDetails(item))
            if !item.draining && (item.selected || item.paused || item.record["coordinator_state"] as? String == "access_denied") {
                Button(t("Pair again…", "重新配对…")) { openPairing(repair: item) }
                    .disabled(!canAdd)
                    .accessibilityLabel(t("Pair again with ", "重新配对 ") + item.name)
            }
            if let hint = item.record["connection_hint"] as? String, !hint.isEmpty {
                Label(hint, systemImage: "exclamationmark.triangle")
                    .font(.callout).foregroundStyle(.orange).fixedSize(horizontal: false, vertical: true)
            }
        }
    }

    private var runtime: some View {
        Section(t("Virtual machines", "虚拟机")) {
            LabeledContent("Multipass", value: runtimeLabel)
            if runtimeMissing {
                Text(t("Pairing works without Multipass. Install it before sharing, then check again.", "没有 Multipass 也可先配对。共享前请安装，然后重新检查。"))
                    .font(.callout).foregroundStyle(.secondary)
            }
            if runtimeMissing, let url = URL(string: "https://canonical.com/multipass/download/macos") {
                Link(t("Get Multipass", "获取 Multipass"), destination: url)
            }
            if state == "paused" || flag("can_recover") {
                Button(t("Check Multipass", "检查 Multipass")) { model.perform("check-runtime") }
            }
        }
    }

    @ViewBuilder private var diagnostics: some View {
        if let report = model.datasets["diagnostics"], !report.isEmpty {
            Section(t("Runner health", "共享端健康检查")) {
                if !model.disconnected && model.status["health"] != nil {
                    if health.diskBlocked || !health.cleanup.isEmpty {
                        Button { model.navigate(.overview) } label: {
                            Label(health.cleanup.isEmpty ? t("Check VM storage…", "检查虚拟机存储…") : t("Review VM cleanup…", "查看虚拟机回收…"),
                                  systemImage: "exclamationmark.triangle")
                        }
                    } else if health.needsAttention || runtimeBlocked {
                        Text(t("Check the affected connections or Multipass above.", "请检查上方的异常连接或 Multipass 状态。"))
                            .foregroundStyle(.secondary)
                    } else if paired && !enabled.isEmpty && enabled.allSatisfy({ $0.record["coordinator_state"] as? String == "connected" }) {
                        Label(t("All enabled teams are connected.", "所有已启用团队均已连接。"), systemImage: "checkmark.circle")
                            .foregroundStyle(.secondary)
                    }
                }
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
        var parts = [item.record["name"] as? String ?? ""]
        if let active = item.record["active_leases"] as? Int, active > 0 {
            parts.append(t(active == 1 ? "1 local VM" : "\(active) local VMs", "本机虚拟机 \(active) 台"))
        }
        if let heartbeat = RunnerDate.parse(item.record["last_heartbeat"] as? String ?? ""), heartbeat.timeIntervalSince1970 > 0 {
            parts.append(t("Last checked ", "上次检查 ") + heartbeat.formatted(date: .abbreviated, time: .standard))
        }
        return parts.filter { !$0.isEmpty }.joined(separator: " · ")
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

struct RunnerInvitation {
    enum Issue { case empty, needsAddress, missingCode, invalidAddress, invalid }
    let address: String
    let code: String
    let includesAddress: Bool
    let host: String?
    let issue: Issue?

    init(_ text: String, fallback: String) {
        let parts = text.split(whereSeparator: { $0.isWhitespace }).map(String.init)
        includesAddress = parts.count == 2
        address = includesAddress ? parts[0] : fallback.trimmingCharacters(in: .whitespacesAndNewlines)
        code = parts.last ?? ""
        host = Self.validHost(address)
        if parts.isEmpty { issue = .empty }
        else if parts.count > 2 { issue = .invalid }
        else if code.contains("://") { issue = .missingCode }
        else if address.isEmpty { issue = .needsAddress }
        else if host == nil { issue = .invalidAddress }
        else { issue = nil }
    }

    private static func validHost(_ address: String) -> String? {
        guard !address.contains(where: { $0.isWhitespace }),
              let url = URLComponents(string: address), let host = url.host, !host.isEmpty,
              url.user == nil, url.password == nil, url.query == nil, url.fragment == nil,
              url.path == "" || url.path == "/", url.port.map({ (1...65535).contains($0) }) ?? true else { return nil }
        let loopback = host == "localhost" || host == "[::1]" || host == "::1" ||
            (IPv4Address(host)?.rawValue.first == 127)
        guard url.scheme?.lowercased() == "https" || (url.scheme?.lowercased() == "http" && loopback) else { return nil }
        return url.port.map { "\(host):\($0)" } ?? host
    }

    func matches(_ other: String?) -> Bool {
        guard let other else { return false }
        let slash = CharacterSet(charactersIn: "/")
        return address.lowercased().trimmingCharacters(in: slash) == other.lowercased().trimmingCharacters(in: slash)
    }
}

enum RunnerDate {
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

    static func limit(totalCPU: Int, totalMemory: Int, reservedCPU: Int, reservedMemory: Int) -> String {
        "\(max(0, totalCPU - reservedCPU)) vCPU · \(gib(max(0, totalMemory - reservedMemory))) GiB"
    }
}

fileprivate struct RunnerHours: Equatable {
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
    static func == (lhs: Self, rhs: Self) -> Bool {
        lhs.days == rhs.days && (lhs.days == "off" ||
            (lhs.startMinutes == rhs.startMinutes && lhs.endMinutes == rhs.endMinutes))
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

fileprivate struct RunnerPolicy: Equatable {
    var cpu: Int
    var memoryMiB: Int
    var ac: Bool
    var slots: Int
    var warmPool: Int
    var smart: Bool
    var idle: Bool
    var hours: RunnerHours

    init(_ snapshot: [String: Any]) {
        cpu = snapshot["reserve_cpu"] as? Int ?? 0
        memoryMiB = snapshot["reserve_memory_mib"] as? Int ?? 0
        ac = snapshot["only_on_ac"] as? Bool ?? false
        slots = max(1, min(4, snapshot["max_runners"] as? Int ?? 1))
        warmPool = max(0, min(slots, snapshot["warm_pool"] as? Int ?? 0))
        smart = snapshot["smart_sharing"] as? Bool ?? false
        idle = snapshot["idle_only"] as? Bool ?? false
        hours = RunnerHours(snapshot["schedule"] as? String ?? "off")
    }

    mutating func setSlots(_ value: Int) {
        slots = value
        warmPool = min(warmPool, value)
    }

    // A periodic refresh may include settings from CLI or from another operator.
    // Keep local edits and let untouched controls reflect the latest saved values.
    func merging(_ next: Self, previous: Self) -> Self {
        var result = self
        if cpu == previous.cpu { result.cpu = next.cpu }
        if memoryMiB == previous.memoryMiB { result.memoryMiB = next.memoryMiB }
        if ac == previous.ac { result.ac = next.ac }
        if slots == previous.slots { result.slots = next.slots }
        if warmPool == previous.warmPool { result.warmPool = next.warmPool }
        // Keep the draft valid if another client made an incompatible edit.
        if result.warmPool > result.slots {
            result.slots = slots
            result.warmPool = warmPool
        }
        if smart == previous.smart { result.smart = next.smart }
        if idle == previous.idle { result.idle = next.idle }
        if hours == previous.hours { result.hours = next.hours }
        return result
    }
}

// Keep drafts on the window model so visiting another pane never discards edits.
// Numeric fields retain incomplete text until a valid value is entered or reverted.
final class RunnerResourceEdits: ObservableObject {
    @Published fileprivate var draft = RunnerPolicy([:])
    @Published fileprivate var cpuText = ""
    @Published fileprivate var memoryText = ""
    @Published private(set) var conflict = false
    fileprivate private(set) var base: RunnerPolicy?

    var hasChanges: Bool {
        guard let base else { return false }
        return draft != base || Self.parseCPU(cpuText, max: base.cpu) != base.cpu
            || Self.parseMemory(memoryText, max: base.memoryMiB) != base.memoryMiB
    }

    func sync(_ snapshot: [String: Any]) {
        guard snapshot["reserve_cpu"] != nil, snapshot["reserve_memory_mib"] != nil else { return }
        update(RunnerPolicy(snapshot))
    }

    // All starts, including the menu and first pairing, use the same validated
    // resource changes as the editor. Only a reviewed conflict may be replaced.
    func reserveFields(_ snapshot: [String: Any], allowConflict: Bool = false) -> [String: String]? {
        guard snapshot["capacity_known"] as? Bool == true,
              let saved = base, saved == RunnerPolicy(snapshot),
              !conflict || allowConflict,
              let cpuMax = snapshot["total_cpu"] as? Int,
              let memoryMax = snapshot["total_memory_mib"] as? Int,
              let cpu = Self.parseCPU(cpuText, max: cpuMax),
              let memory = Self.parseMemory(memoryText, max: memoryMax),
              draft.hours.days == "off" || draft.hours.startMinutes != draft.hours.endMinutes
        else { return nil }
        var fields = ["cpu": String(cpu), "memory_mib": String(memory)]
        fields["revision"] = snapshot["reserve_revision"] as? String
        if draft.ac != saved.ac { fields["only_on_ac"] = String(draft.ac) }
        if draft.slots != saved.slots { fields["max_runners"] = String(draft.slots) }
        if draft.warmPool != saved.warmPool { fields["warm_pool"] = String(draft.warmPool) }
        if draft.smart != saved.smart { fields["smart_sharing"] = String(draft.smart) }
        if draft.idle != saved.idle { fields["idle_only"] = String(draft.idle) }
        if draft.hours != saved.hours { fields["schedule"] = draft.hours.schedule }
        return fields
    }

    static func parseCPU(_ value: String, max: Int) -> Int? {
        let text = value.trimmingCharacters(in: .whitespacesAndNewlines)
        guard text.allSatisfy({ $0.isNumber }), let count = Int(text), count >= 0, count <= max else { return nil }
        return count
    }

    static func parseMemory(_ value: String, max: Int) -> Int? {
        let text = value.trimmingCharacters(in: .whitespacesAndNewlines)
        guard text.allSatisfy({ $0.isNumber || $0 == "." }),
              let gib = Double(text), gib.isFinite, gib >= 0, gib <= Double(max) / 1024 else { return nil }
        return Int((gib * 1024).rounded())
    }
    static func memoryInput(_ mib: Int) -> String {
        (Double(mib) / 1024).formatted(.number.locale(Locale(identifier: "en_US_POSIX"))
            .grouping(.never).precision(.fractionLength(0...10)))
    }
    fileprivate func revert(_ current: RunnerPolicy) {
        base = current
        draft = current
        cpuText = String(current.cpu)
        memoryText = Self.memoryInput(current.memoryMiB)
        conflict = false
    }
    fileprivate func update(_ current: RunnerPolicy) {
        guard let base else { return revert(current) }
        guard base != current else { return }
        if draft == current && Self.parseCPU(cpuText, max: current.cpu) == current.cpu
            && Self.parseMemory(memoryText, max: current.memoryMiB) == current.memoryMiB {
            return revert(current)
        }
        let old = draft
        let cpuEdited = Self.parseCPU(cpuText, max: base.cpu) != base.cpu
        let memoryEdited = Self.parseMemory(memoryText, max: base.memoryMiB) != base.memoryMiB
        if !cpuEdited { cpuText = String(current.cpu) }
        if !memoryEdited { memoryText = Self.memoryInput(current.memoryMiB) }
        if (cpuEdited && current.cpu != base.cpu && old.cpu != current.cpu)
            || (memoryEdited && current.memoryMiB != base.memoryMiB && old.memoryMiB != current.memoryMiB)
            || (old.slots != base.slots && current.slots != base.slots && old.slots != current.slots)
            || (old.warmPool != base.warmPool && current.warmPool != base.warmPool && old.warmPool != current.warmPool)
            || (old.warmPool != base.warmPool && current.slots != base.slots && old.warmPool > current.slots)
            || (old.slots != base.slots && current.warmPool != base.warmPool && current.warmPool > old.slots)
            || (old.hours != base.hours && current.hours != base.hours && old.hours != current.hours) {
            conflict = true
        }
        draft = draft.merging(current, previous: base)
        self.base = current
    }
}

private struct RunnerResources: View {
    @ObservedObject var model: NativePanelModel
    @ObservedObject var edits: RunnerResourceEdits
    @State private var savedNotice = false
    @State private var overwriteRevision: String?
    @State private var confirmOverwrite = false
    private var draft: RunnerPolicy { edits.draft }
    private var saved: RunnerPolicy? {
        model.status["reserve_cpu"] == nil ? nil : RunnerPolicy(model.status)
    }
    private var smartSupported: Bool { model.status["smart_supported"] as? Bool == true }
    private var cpuMax: Int { model.status["total_cpu"] as? Int ?? 0 }
    private var memoryMax: Int { model.status["total_memory_mib"] as? Int ?? 0 }
    private func t(_ en: String, _ zh: String) -> String { model.t(en, zh) }
    private var cpu: Int? { RunnerResourceEdits.parseCPU(edits.cpuText, max: cpuMax) }
    private var memory: Int? { RunnerResourceEdits.parseMemory(edits.memoryText, max: memoryMax) }
    private var valid: Bool {
        edits.reserveFields(model.status, allowConflict: true) != nil
    }
    private var changed: Bool { edits.hasChanges }
    private func setCPU(_ value: Int) {
        edits.draft.cpu = value
        edits.cpuText = String(value)
    }
    private func setMemory(_ value: Int) {
        edits.draft.memoryMiB = value
        edits.memoryText = RunnerResourceEdits.memoryInput(value)
    }

    var body: some View {
        Form {
            if model.status["capacity_known"] as? Bool == true {
                if smartSupported || saved?.smart == true {
                    sharingControls
                }
                Section {
                    LabeledContent {
                        HStack {
                            TextField("CPU", text: Binding(get: { edits.cpuText }, set: { text in
                                edits.cpuText = text
                                if let cpu { edits.draft.cpu = cpu }
                            })).labelsHidden().frame(width: 65)
                            Stepper(t("Reserved CPU cores", "保留 CPU 核数"),
                                    value: Binding(get: { draft.cpu }, set: setCPU), in: 0...max(0, cpuMax))
                                .labelsHidden()
                        }
                    } label: { Label(t("CPU cores", "CPU 核数"), systemImage: "cpu") }
                    if cpu == nil {
                        Text(t("Enter a whole number from 0 to \(cpuMax).", "请输入 0 至 \(cpuMax) 的整数。")).foregroundStyle(.red)
                    }
                    LabeledContent {
                        HStack {
                            TextField("GiB", text: Binding(get: { edits.memoryText }, set: { text in
                                edits.memoryText = text
                                if let memory { edits.draft.memoryMiB = memory }
                            })).labelsHidden().frame(width: 98)
                            Text("GiB").foregroundStyle(.secondary)
                            Stepper(t("Reserved memory", "保留内存"), value: Binding(
                                get: { Double(draft.memoryMiB) / 1024 },
                                set: { setMemory(Int(($0 * 1024).rounded())) }
                            ), in: 0...Double(max(memoryMax, 0)) / 1024, step: 0.5)
                                .labelsHidden()
                                .accessibilityValue(Text(RunnerResourceEdits.memoryInput(draft.memoryMiB) + " GiB"))
                        }
                    } label: { Label(t("Memory", "内存"), systemImage: "memorychip") }
                    if memory == nil {
                        Text(t("Enter 0–\(RunnerSize.gib(memoryMax)) GiB, for example 4.5.", "请输入 0 至 \(RunnerSize.gib(memoryMax)) GiB，例如 4.5。")).foregroundStyle(.red)
                    }
                    if let cpu, let memory {
                        let proposed = RunnerSize.limit(totalCPU: cpuMax, totalMemory: memoryMax,
                                                        reservedCPU: cpu, reservedMemory: memory)
                        if let saved, cpu != saved.cpu || memory != saved.memoryMiB {
                            LabeledContent(t("Current sharing limit", "当前共享上限"),
                                           value: RunnerSize.limit(totalCPU: cpuMax, totalMemory: memoryMax,
                                                                   reservedCPU: saved.cpu, reservedMemory: saved.memoryMiB))
                            LabeledContent(t("After saving", "保存后"), value: proposed)
                        } else {
                            LabeledContent(t("Sharing limit", "共享上限"), value: proposed)
                        }
                        if cpu == cpuMax || memoryMax - memory < 1536 {
                            Label(t("Leave at least one core and 1.5 GiB for a 1 GiB VM and its overhead.",
                                    "请至少留出 1 核和 1.5 GiB，供 1 GiB 虚拟机及其额外开销使用。"), systemImage: "exclamationmark.triangle")
                                .foregroundStyle(.orange)
                        }
                    }
                    Stepper(value: Binding(get: { draft.slots }, set: { edits.draft.setSlots($0) }), in: 1...4) {
                        LabeledContent(t("Maximum parallel VMs", "并发虚拟机上限"), value: String(draft.slots))
                    }
                    Text(t("All teams share this limit and the available CPU and memory. Lowering it lets active jobs finish.",
                           "所有团队共用并发上限和可用的 CPU、内存。调低上限时，已有任务会继续运行。")).font(.callout).foregroundStyle(.secondary)
                } header: {
                    Text(t("Reserve for this Mac", "为这台 Mac 保留"))
                } footer: {
                    Text(t("This Mac has \(cpuMax) CPU cores and \(RunnerSize.gib(memoryMax)) GiB. Actual availability also depends on memory pressure, VM overhead and free storage.",
                           "这台 Mac 共有 \(cpuMax) 核和 \(RunnerSize.gib(memoryMax)) GiB 内存。实际可用量还取决于内存压力、虚拟机开销和磁盘空间。"))
                }
                warmPoolControls
                Section(t("Start new jobs", "接收新任务")) {
                    Toggle(t("Only on external power", "仅在接通电源时"), isOn: $edits.draft.ac)
                    Toggle(t("Only after 15 minutes of inactivity", "仅在电脑连续空闲 15 分钟后"), isOn: $edits.draft.idle)
                    Picker(t("Sharing hours", "共享时段"), selection: $edits.draft.hours.days) {
                        Text(t("Any time", "全天")).tag("off")
                        Text(t("Daily", "每天")).tag("daily")
                        Text(t("Weekdays", "工作日")).tag("weekdays")
                    }
                    if draft.hours.days != "off" {
                        DatePicker(t("From", "开始"), selection: time($edits.draft.hours.startMinutes), displayedComponents: .hourAndMinute)
                        DatePicker(t("Until", "结束"), selection: time($edits.draft.hours.endMinutes), displayedComponents: .hourAndMinute)
                        if draft.hours.startMinutes == draft.hours.endMinutes {
                            Text(t("Choose different start and end times.", "开始与结束时间须不同。")).foregroundStyle(.red)
                        } else if draft.hours.endMinutes < draft.hours.startMinutes {
                            Text(draft.hours.days == "weekdays"
                                 ? t("Weekday windows end the next morning, including Saturday morning.", "工作日时段在次日上午结束，包含周六上午。")
                                 : t("The window ends the following day.", "共享时段将在次日结束。")).foregroundStyle(.secondary)
                        }
                    }
                }
                .toggleStyle(.switch)
            } else {
                Text(t("Mac capacity is unavailable.", "暂时无法读取本机容量。"))
                Button(t("Refresh", "刷新")) { model.refresh() }
            }
        }
        .formStyle(.grouped)
        .safeAreaInset(edge: .bottom, spacing: 0) {
            if model.status["capacity_known"] as? Bool == true, let saved {
                VStack(spacing: 0) {
                    Divider()
                    HStack {
                        if changed && edits.conflict {
                            Label(t("Settings changed elsewhere", "设置已在别处更改"), systemImage: "exclamationmark.triangle")
                                .foregroundStyle(.orange).fixedSize(horizontal: false, vertical: true)
                        } else if changed {
                            Text(t("Unsaved changes", "有未保存的更改")).foregroundStyle(.secondary)
                        } else if savedNotice {
                            Label(t("Saved", "已保存"), systemImage: "checkmark.circle.fill").foregroundStyle(.green)
                        }
                        Spacer()
                        Button(t("Revert", "还原")) { edits.revert(saved) }
                            .disabled(!changed && !edits.conflict)
                        Button(edits.conflict ? t("Review…", "核对…") : t("Save changes", "保存更改")) {
                            if edits.conflict {
                                overwriteRevision = model.status["reserve_revision"] as? String
                                confirmOverwrite = true
                            } else {
                                save()
                            }
                        }
                            .buttonStyle(.borderedProminent)
                            .keyboardShortcut("s", modifiers: .command)
                            .disabled(!valid || !changed)
                    }.padding(.horizontal, 20).padding(.vertical, 12)
                }.background(.bar).disabled(model.busy)
            }
        }
        .alert(t("Replace the latest settings?", "覆盖最新设置？"), isPresented: $confirmOverwrite) {
            Button(t("Keep Editing", "继续编辑"), role: .cancel) {}
            Button(t("Save My Changes", "保存我的更改"), role: .destructive) {
                guard overwriteRevision == model.status["reserve_revision"] as? String else {
                    model.errorMessage = t("Settings changed again. Review the latest values.", "设置再次变更，请重新核对。")
                    return
                }
                save(allowConflict: true)
            }
        } message: {
            if let saved {
                Text(t("These values changed while you were editing. Revert to use the latest settings, or save your changes to replace them.",
                       "编辑期间设置已变更。可返回并点「还原」使用最新设置，或保存自己的更改来覆盖。")
                     + "\n\n" + comparison(saved))
            }
        }
        .onChange(of: saved, initial: true) { _, current in
            if let current { edits.update(current) }
        }
        .onChange(of: model.resultRevision) { _, _ in
            if model.lastCommand == "reserve", let saved {
                edits.revert(saved)
                savedNotice = true
            }
        }
        .task(id: savedNotice) {
            guard savedNotice else { return }
            try? await Task.sleep(for: .seconds(3))
            if !Task.isCancelled { savedNotice = false }
        }
    }

    private var sharingControls: some View {
        Section {
            Picker(t("Sharing mode", "共享模式"), selection: $edits.draft.smart) {
                Text(t("Fixed", "固定")).tag(false)
                Text(t("Smart", "智能")).tag(true).disabled(!smartSupported)
            }.pickerStyle(.segmented)
        } footer: {
            if !smartSupported {
                Text(t("Smart Sharing is unavailable in this build. Choose Fixed to continue sharing.",
                       "当前版本不支持智能共享，请选择固定模式继续共享。"))
            } else if draft.smart {
                Text(t("Smart Sharing reduces or pauses new work when this Mac is busy. Capacity returns automatically as the load drops. Running jobs keep their resources.",
                       "智能共享会在 Mac 繁忙时减少或暂停接单，负载降低后自动恢复。正在运行的任务保留原来的资源。"))
            } else {
                Text(t("Fixed mode uses your limits and available memory. Choose Smart to adjust new work as this Mac gets busy.",
                       "固定模式按共享上限和可用内存接单。选择智能模式后，Mac 繁忙时会自动减少接单。"))
            }
        }
    }

    private var warmPoolControls: some View {
        Section {
            Picker(t("Warm Pool", "预热池"), selection: $edits.draft.warmPool) {
                Text(t("Off", "关闭")).tag(0)
                ForEach(1...draft.slots, id: \.self) { n in
                    Text(t(n == 1 ? "1 VM" : "\(n) VMs", "\(n) 台")).tag(n)
                }
            }
            if draft.warmPool > 0, let cpu, let memory,
               cpuMax - cpu < draft.warmPool * 2 || memoryMax - memory < draft.warmPool * (3072 + 512) {
                Label(t("Your sharing limits allow fewer VMs than requested. Runner will only prepare the VMs that fit.",
                        "当前共享上限无法容纳全部预热虚拟机。Runner 只会在可用额度内预热。"), systemImage: "info.circle")
                    .font(.callout).foregroundStyle(.secondary)
            }
        } footer: {
            Text(t("With Warm Pool off, VMs start on demand. All teams can reuse a stopped template that uses only disk space. Each prewarmed VM reserves one slot, 2 vCPUs and 3 GiB plus 512 MiB of overhead for jobs without Docker.",
                   "关闭预热池时，接到任务才启动虚拟机。各团队可共用一份关机模板，闲时只占磁盘。每台预热 VM 从准备起就占用 1 个并发名额、2 vCPU 和 3 GiB 内存，另计 512 MiB 开销，适用于无需 Docker 的任务。"))
        }
    }

    private func comparison(_ saved: RunnerPolicy) -> String {
        var lines: [String] = []
        if saved.smart != draft.smart {
            let fixed = t("Fixed", "固定"), smart = t("Smart", "智能")
            lines.append(t("Sharing mode", "共享模式") + "  \(saved.smart ? smart : fixed) → \(draft.smart ? smart : fixed)")
        }
        if saved.cpu != draft.cpu { lines.append(t("CPU cores", "CPU 核数") + "  \(saved.cpu) → \(draft.cpu)") }
        if saved.memoryMiB != draft.memoryMiB {
            lines.append(t("Memory", "内存") + "  \(RunnerSize.gib(saved.memoryMiB)) → \(RunnerSize.gib(draft.memoryMiB)) GiB")
        }
        if saved.slots != draft.slots { lines.append(t("Parallel VMs", "并发上限") + "  \(saved.slots) → \(draft.slots)") }
        if saved.warmPool != draft.warmPool { lines.append(t("Warm Pool", "预热池") + "  \(saved.warmPool) → \(draft.warmPool)") }
        if saved.hours != draft.hours { lines.append(t("Hours", "共享时段") + "  \(saved.hours.schedule) → \(draft.hours.schedule)") }
        return lines.joined(separator: "\n")
    }

    private func save(allowConflict: Bool = false) {
        guard let fields = edits.reserveFields(model.status, allowConflict: allowConflict) else { return }
        model.perform("reserve", fields)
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

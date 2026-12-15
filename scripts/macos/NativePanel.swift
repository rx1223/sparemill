import AppKit
import SwiftUI

enum NativeSection: String, CaseIterable, Identifiable {
    case overview, resources, connection, jobs, devices, github, repository, pools, general, updates
    var id: Self { self }

    func title(_ chinese: Bool) -> String {
        switch self {
        case .overview: return chinese ? "概览" : "Overview"
        case .resources: return chinese ? "资源与时段" : "Resources & Schedule"
        case .connection: return chinese ? "团队连接" : "Team Connections"
        case .jobs: return chinese ? "任务" : "Jobs"
        case .devices: return chinese ? "设备与邀请" : "Devices & Invitations"
        case .github: return chinese ? "GitHub 连接" : "GitHub Connections"
        case .repository: return chinese ? "仓库" : "Repositories"
        case .pools: return chinese ? "Runner 池" : "Runner Pools"
        case .general: return chinese ? "通用设置" : "General"
        case .updates: return chinese ? "软件更新" : "Software Updates"
        }
    }

    var symbol: String {
        switch self {
        case .overview: return "gauge.with.dots.needle.50percent"
        case .resources: return "cpu"
        case .connection: return "point.3.connected.trianglepath.dotted"
        case .jobs: return "list.bullet.rectangle"
        case .devices: return "desktopcomputer"
        case .github: return "link"
        case .repository: return "folder"
        case .pools: return "rectangle.3.group"
        case .general: return "gearshape"
        case .updates: return "arrow.down.circle"
        }
    }
}

final class NativePanelModel: ObservableObject {
    let role: String
    let version = Bundle.main.object(forInfoDictionaryKey: "CFBundleShortVersionString") as? String ?? ""
    private let send: (String, [String: String]) -> Void
    @Published var section: NativeSection = .overview
    @Published var status: [String: Any] = [:]
    @Published var datasets: [String: [String: Any]] = [:]
    @Published var chinese = false
    @Published var disconnected = false
    @Published var serviceNotice = ""
    @Published var errorMessage = ""
    @Published var lastCommand = ""
    @Published var result: [String: Any] = [:]
    @Published var resultRevision = 0
    @Published private var pending: String?
    private var pendingRepository: String?
    var busy: Bool { pending != nil || disconnected }
    private var refreshing = false
    private var firstSnapshot = true
    private var choseSection = false
    // A completed installation can appear on several refreshes and sidebar visits.
    var offeredGitHubConnectionID = ""

    init(role: String, send: @escaping (String, [String: String]) -> Void) {
        self.role = role
        self.send = send
    }

    func t(_ en: String, _ zh: String) -> String { chinese ? zh : en }

    func navigate(_ section: NativeSection) {
        choseSection = true
        self.section = section
    }

    func perform(_ command: String, _ fields: [String: String] = [:]) {
        guard !busy else { return }
        var fields = fields
        // A CLI user can switch the repository between a snapshot and an action.
        // Only scope commands that implicitly address the selected repository.
        if role == "coordinator", let id = status["connection_id"] as? String, !id.isEmpty,
           ["configure", "app-connect", "app-cancel", "queue", "smoke", "smoke-run",
            "smoke-setup", "jobs-export", "workflow-catalog", "workflow-review"].contains(command) {
            fields["connection_id"] = id
        }
        pendingRepository = role == "coordinator" ? fields["connection_id"] : nil
        pending = command
        errorMessage = ""
        send(command, fields)
    }

    func refresh() {
        guard !refreshing, pending == nil else { return }
        refreshing = true
        send("refresh", [:])
    }

    func receive(_ reply: [String: Any]) {
        if let lang = reply["language"] as? String { chinese = lang.hasPrefix("zh") }
        guard let command = reply["command"] as? String, !command.isEmpty else { return }
        disconnected = reply["disconnected"] as? Bool == true
        serviceNotice = reply["service_notice"] as? String ?? ""
        if disconnected {
            if command == "refresh" { refreshing = false }
            if pending == command {
                pending = nil
                pendingRepository = nil
                errorMessage = t("The service did not confirm this action. Check its result before trying again.", "后台未确认这次操作。请先核对结果，再决定是否重试。")
            }
            return
        }
        if let snapshot = reply["status"] as? [String: Any], !snapshot.isEmpty {
            if role == "coordinator", status["connection_id"] as? String != snapshot["connection_id"] as? String {
                // Workflow links, previous YAML and queue rows belong to one repository.
                lastCommand = ""
                result = [:]
                datasets = [:]
            }
            status = snapshot
            if firstSnapshot {
                firstSnapshot = false
                if !choseSection {
                    if role == "runner", snapshot["paired"] as? Bool == false { section = .connection }
                    if role == "coordinator", snapshot["configured"] as? Bool == false {
                        let legacySetup = !(snapshot["app_setup"] as? String ?? "").isEmpty
                        section = legacySetup ? .repository : .github
                    }
                }
            }
        }
        if let values = reply["datasets"] as? [String: [String: Any]] { datasets = values }
        let error = reply["error"] as? String ?? ""
        if command == "refresh" {
            refreshing = false
            if !error.isEmpty { errorMessage = error }
        } else if pending == command {
            pending = nil
            errorMessage = error
            let previous = pendingRepository
            pendingRepository = nil
            if let previous, previous != status["connection_id"] as? String {
                if error.isEmpty {
                    errorMessage = t("The selected repository changed. Check the original repository for the result.",
                                     "当前仓库已切换，请在原仓库中确认操作结果。")
                }
                return
            }
            if error.isEmpty {
                lastCommand = command
                result = reply["result"] as? [String: Any] ?? [:]
                if role == "coordinator", ["app-connect", "github-connect", "github-connection"].contains(command),
                   let target = result["url"] as? String {
                    // The browser receives the one-use ticket. Never save or display it.
                    result = [:]
                    if !openGitHubSetup(target) {
                        errorMessage = t("Unable to open GitHub. Try again from GitHub Connections.", "无法打开 GitHub，请在「GitHub 连接」中重试。")
                    }
                }
                resultRevision += 1
            }
        }
    }

    private func openGitHubSetup(_ target: String) -> Bool {
        guard let url = URL(string: target),
              target.hasPrefix("http://127.0.0.1:8786/github-app/start?ticket=") ||
              (target.hasPrefix("https://github.com/apps/") && url.path.hasSuffix("/installations/new"))
        else { return false }
        return NSWorkspace.shared.open(url)
    }
}

// Keep controls tied to the connection ID even as rows move on a refresh.
struct NativeConnection: Identifiable {
    let id: String
    let name: String
    let selected: Bool
    let paused: Bool
    let draining: Bool
    let busy: Bool
    let record: [String: Any]

    init?(_ record: [String: Any]) {
        guard let id = record["id"] as? String, !id.isEmpty,
              let name = (record["repository"] ?? record["coordinator_url"]) as? String, !name.isEmpty else { return nil }
        self.id = id
        self.name = name
        self.record = record
        selected = record["selected"] as? Bool == true
        paused = record["paused"] as? Bool == true
        draining = record["draining"] as? Bool == true
        busy = record["busy"] as? Bool == true || (record["active_leases"] as? Int ?? 0) > 0
    }
}

extension NativePanelModel {
    var connections: [NativeConnection] {
        (status["connections"] as? [[String: Any]] ?? []).compactMap(NativeConnection.init)
    }

    func connectionAction(_ action: String, _ connection: NativeConnection) {
        perform("connection", ["action": action, "id": connection.id])
    }
}

struct NativeConnectionRow: View {
    @ObservedObject var model: NativePanelModel
    let item: NativeConnection
    let details: String
    @State private var confirming = false
    private var runner: Bool { model.role == "runner" }

    private var status: String {
        if item.draining { return model.t("Disconnecting after cleanup", "回收后断开") }
        if item.paused { return item.busy ? model.t("Pausing after this job", "当前任务完成后暂停") : model.t("Paused", "已暂停") }
        if item.busy { return model.t("Running", "运行中") }
        if item.record["pool_id"] as? String == "none" { return model.t("Waiting for pool", "等待分配设备池") }
        return model.t("Enabled", "已启用")
    }

    var body: some View {
        HStack(spacing: 12) {
            Image(systemName: item.selected ? "checkmark.circle.fill" : (runner ? "network" : "folder"))
                .font(.title2).foregroundStyle(item.selected ? Color.accentColor : Color.secondary)
                .accessibilityHidden(true)
            VStack(alignment: .leading, spacing: 4) {
                Text(item.name).fontWeight(.medium).textSelection(.enabled).truncationMode(.middle).lineLimit(2).help(item.name)
                Text([status, details].filter { !$0.isEmpty }.joined(separator: " · "))
                    .font(.caption).foregroundStyle(.secondary)
            }
            Spacer(minLength: 0)
            if item.draining && !runner {
                Button(model.t("Cancel Disconnect", "取消断开")) { model.connectionAction("pause", item) }
                    .help(model.t("Keep this connection paused so you can update its credentials.", "保留连接并保持暂停，以便更新凭据。"))
            } else if !item.draining {
                if item.selected {
                    Text(runner ? model.t("Primary", "主连接") : model.t("Selected", "当前仓库"))
                        .font(.caption.weight(.medium)).foregroundStyle(Color.accentColor)
                } else {
                    Button(runner ? model.t("Make Primary", "设为主连接") : model.t("Switch", "切换")) {
                        model.connectionAction("switch", item)
                    }
                }
                Button(item.paused ? model.t("Resume", "恢复") : model.t("Pause", "暂停")) {
                    model.connectionAction(item.paused ? "resume" : "pause", item)
                }
                Menu {
                    Button(model.t("Disconnect…", "断开连接…"), role: .destructive) { confirming = true }
                } label: { Image(systemName: "ellipsis.circle") }
                .menuStyle(.borderlessButton).fixedSize()
                .accessibilityLabel(model.t("Connection actions for ", "连接操作 ") + item.name)
            }
        }
        .padding(.vertical, 4)
        .disabled(model.busy)
        .confirmationDialog(model.t("Disconnect ", "断开连接 ") + item.name + model.t("?", "？"),
                            isPresented: $confirming, titleVisibility: .visible) {
            Button(model.t("Disconnect", "断开连接"), role: .destructive) { model.connectionAction("disconnect", item) }
            Button(model.t("Cancel", "取消"), role: .cancel) {}
        } message: {
            Text(runner
                ? model.t("This Mac will finish any current job and forget this pairing. Rejoining requires a new invitation. The administrator can revoke the old device record.",
                          "这台 Mac 将完成当前任务，再移除本机配对。重新加入需要新邀请。管理员可在原管理端撤销旧设备授权。")
                : model.t("New jobs will stop. Running jobs will finish before this repository is disconnected. GitHub permissions and paired devices will stay in place.",
                          "将停止分配新任务，已有任务结束后再断开此仓库。GitHub 授权和设备配对将保留。"))
        }
    }
}

private struct DesktopRoot: View {
    @ObservedObject var model: NativePanelModel

    private var selection: Binding<NativeSection?> {
        Binding(get: { model.section }, set: { if let section = $0 { model.navigate(section) } })
    }

    private func rows(_ sections: [NativeSection]) -> some View {
        ForEach(sections) { item in
            Label(item.title(model.chinese), systemImage: item.symbol).tag(item)
        }
    }

    var body: some View {
        NavigationSplitView {
            List(selection: selection) {
                Section(model.role == "runner" ? model.t("This Mac", "这台 Mac") : model.t("Workspace", "工作区")) {
                    rows(model.role == "runner" ? [.overview, .resources, .connection] : [.overview, .jobs])
                }
                if model.role == "coordinator" {
                    Section(model.t("Access", "访问管理")) { rows([.github, .repository, .pools, .devices]) }
                }
                Section(model.t("Settings", "设置")) { rows([.general, .updates]) }
            }
            .listStyle(.sidebar)
            .navigationSplitViewColumnWidth(min: 162, ideal: 205, max: 260)
        } detail: {
            VStack(alignment: .leading, spacing: 0) {
                if model.disconnected {
                    Label(model.t("Reconnecting to the local service…", "正在重新连接本机服务…"), systemImage: "arrow.triangle.2.circlepath")
                        .padding(12)
                } else if !model.serviceNotice.isEmpty {
                    Label(model.serviceNotice, systemImage: "arrow.triangle.2.circlepath")
                        .padding(12)
                    Divider()
                }
                if !model.errorMessage.isEmpty {
                    HStack(alignment: .firstTextBaseline) {
                        Image(systemName: "exclamationmark.triangle.fill").foregroundStyle(.orange)
                        Text(model.errorMessage).textSelection(.enabled)
                        Spacer()
                        Button { model.errorMessage = "" } label: { Image(systemName: "xmark") }
                            .buttonStyle(.borderless)
                            .accessibilityLabel(model.t("Dismiss", "关闭"))
                    }
                    .padding(12)
                    Divider()
                }
                if model.status.isEmpty && model.errorMessage.isEmpty {
                    ProgressView(model.t("Connecting…", "正在连接…")).frame(maxWidth: .infinity, maxHeight: .infinity)
                } else if model.section == .updates {
                    NativeUpdates(model: model)
                } else if model.section == .general {
                    Form {
                        Section(model.t("Appearance", "外观")) {
                            Picker(model.t("Language", "语言"), selection: Binding(get: { model.chinese ? "zh-CN" : "en" }, set: { model.perform("language", ["language": $0]) })) {
                                Text("English").tag("en")
                                Text("简体中文").tag("zh-CN")
                            }.disabled(model.busy)
                        }
                        Section { LabeledContent(model.t("Version", "版本"), value: model.version) }
                    }.formStyle(.grouped)
                } else {
                    #if SPAREMILL_RUNNER
                    NativeRunnerView(model: model, section: model.section)
                    #else
                    NativeCoordinatorView(model: model, section: model.section)
                    #endif
                }
            }
            .frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .topLeading)
            .navigationTitle(model.section.title(model.chinese))
            .toolbar {
                ToolbarItem(placement: .primaryAction) {
                    Button(action: model.refresh) {
                        Label(model.t("Refresh", "刷新"), systemImage: "arrow.clockwise")
                    }
                    .keyboardShortcut("r", modifiers: .command)
                    .help(model.t("Refresh status", "刷新状态"))
                }
            }
        }
        .navigationSplitViewStyle(.balanced)
        .environment(\.locale, Locale(identifier: model.chinese ? "zh-Hans" : "en"))
    }
}

private struct NativeUpdates: View {
    @ObservedObject var model: NativePanelModel
    var body: some View {
        let state = model.datasets["updates"] ?? [:]
        let checking = state["busy"] as? Bool == true
        let available = state["available"] as? Bool == true
        let staged = state["staged"] as? Bool == true
        let postponed = state["postponed"] as? Bool == true
        let limited = state["rate_limited"] as? Bool == true
        let automatic = state["automatic"] as? Bool == true
        Form {
            Section(model.t("Software Updates", "软件更新")) {
                LabeledContent(model.t("Installed version", "已安装版本"), value: model.version)
                Link(model.t("SpareMill releases on GitHub", "在 GitHub 查看余力发布记录"),
                     destination: URL(string: "https://github.com/rx1223/sparemill/releases")!)
                Toggle(model.t("Automatically check for updates", "自动检查更新"), isOn: Binding(get: { automatic }, set: { model.perform("update-auto", ["enabled": String($0)]) }))
                    .disabled(!available || model.busy)
                if staged, let target = state["target"] as? String, !target.isEmpty {
                    LabeledContent(model.t("Ready to install", "待安装版本"), value: target)
                }
                HStack {
                    if checking { ProgressView().controlSize(.small) }
                    Text(state["message"] as? String ?? "")
                        .foregroundStyle(.secondary).fixedSize(horizontal: false, vertical: true)
                    Spacer()
                    if staged {
                        Button(postponed ? model.t("Restart When Idle", "空闲时重启") : model.t("Postpone Restart", "推迟重启")) {
                            model.perform(postponed ? "update-resume" : "update-later")
                        }
                        .fixedSize()
                        .disabled(!available || checking || model.busy)
                    } else {
                        Button(model.t("Check for Updates", "检查更新")) { model.perform("update-check") }
                            .fixedSize()
                            .disabled(!available || checking || limited || model.busy)
                    }
                }
                if let checked = state["last_check"] as? String, !checked.isEmpty {
                    LabeledContent(model.t("Last checked", "上次检查"), value: checked)
                }
                if let next = state["next_check"] as? String, !next.isEmpty {
                    let label = !automatic ? model.t("Check again after", "可再次检查时间")
                        : limited ? model.t("Automatic retry", "自动重试时间") : model.t("Next check", "下次检查")
                    LabeledContent(label, value: next)
                }
                if available {
                    Text(model.t("When enabled, automatic checks start shortly after launch and repeat about every six hours. If an update is ready, SpareMill pauses new jobs, waits for jobs and cleanup to finish, then restarts and restores your sharing or pause state.",
                                 "开启自动检查后，应用会在启动后稍等片刻再检查，之后约每 6 小时检查一次。新版就绪后先暂停接单，等任务及清理完成再自动重启，并恢复原先的共享或暂停状态。"))
                        .font(.callout).foregroundStyle(.secondary)
                } else {
                    Text(model.t("Automatic updates are unavailable in this build. Download the latest Mac app from GitHub.",
                                 "当前版本不支持自动更新。请从 GitHub 下载最新版 Mac 应用。"))
                        .font(.callout).foregroundStyle(.secondary)
                }
            }
        }.formStyle(.grouped)
    }
}

final class NativePanelWindow: NSObject, NSWindowDelegate {
    let window: NSWindow

    init(name: String, model: NativePanelModel) {
        let content = NSHostingController(rootView: DesktopRoot(model: model))
        window = NSWindow(contentViewController: content)
        super.init()
        window.styleMask = [.titled, .resizable, .closable, .miniaturizable, .fullSizeContentView]
        window.title = name
        window.toolbarStyle = .unified
        window.setContentSize(NSSize(width: 930, height: 640))
        window.minSize = NSSize(width: 720, height: 475)
        window.isReleasedWhenClosed = false
        window.isRestorable = false
        window.delegate = self
        window.center()
        window.setFrameAutosaveName("SpareMill-native-" + model.role)
    }

    func bringForward() {
        if NSApp.activationPolicy() != .regular { NSApp.setActivationPolicy(.regular) }
        if window.isMiniaturized { window.deminiaturize(nil) }
        window.makeKeyAndOrderFront(nil)
        NSApp.activate(ignoringOtherApps: true)
    }
    func windowWillClose(_ notification: Notification) { NSApp.setActivationPolicy(.accessory) }
}

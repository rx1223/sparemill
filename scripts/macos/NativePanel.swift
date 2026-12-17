import AppKit
import SwiftUI
import ServiceManagement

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
    @Published private(set) var refreshing = false
    @Published private(set) var manualRefresh = false
    @Published private(set) var lastUpdated: Date?
    @Published var showDiscard = false
    private var destination: NativeSection?
    @Published var repositoryEdited = false
    #if SPAREMILL_RUNNER
    let runnerEdits = RunnerResourceEdits()
    @Published var pairDeviceName = ""
    @Published var pairAddress = ""
    @Published var pairingHasSecret = false
    @Published var showStartChoice = false
    private struct StartRequest {
        let command: String
        let fields: [String: String]
    }
    private var requestedStart: StartRequest?
    private var afterSave: StartRequest?

    // A start from the menu bar, overview or first pairing must use the same
    // explicit choice. Never carry a failed or unconfirmed save into a retry.
    var canSaveAndStart: Bool { runnerEdits.reserveFields(status) != nil }

    func resolveStart(save: Bool?) {
        let request = requestedStart
        requestedStart = nil
        showStartChoice = false
        guard let request, let save, !busy else { return }
        if save {
            guard let fields = runnerEdits.reserveFields(status) else {
                errorMessage = t("Review Resources & Schedule before sharing.", "请先检查资源与时段设置。")
                return
            }
            afterSave = request
            submit("reserve", fields)
        } else {
            submit(request.command, request.fields)
        }
    }
    #else
    // Freeze the editor if a CLI client changes the active repository. Do not
    // put another repository's credentials, datasets or revision under its draft.
    @Published private(set) var externalRepository: String?
    private var deferredStatus: [String: Any]?
    private var deferredData: [String: [String: Any]]?
    func discardForExternalChange() {
        destination = .repository
        showDiscard = true
    }
    func resumeEditingRepository() {
        guard let id = status["connection_id"] as? String, !id.isEmpty else { return }
        perform("connection", ["action": "switch", "id": id])
    }
    #endif
    var performingAction: Bool { pending != nil }
    var preparingRestart: Bool { pending == "update-confirm" }
    var hasUnsavedEdits: Bool {
        #if SPAREMILL_RUNNER
        return runnerEdits.hasChanges || pairingHasSecret || requestedStart != nil || afterSave != nil
        #else
        return repositoryEdited
        #endif
    }

    var draftSection: NativeSection? {
        #if SPAREMILL_RUNNER
        if pairingHasSecret { return .connection }
        if runnerEdits.hasChanges { return .resources }
        #else
        if repositoryEdited { return .repository }
        #endif
        return nil
    }

    // A poll can be in flight when the user starts editing. Make the last
    // decision on the main thread, then lock input until the bridge replies.
    func confirmRestartIfIdle(hidden: Bool) {
        guard !busy, !hasUnsavedEdits, !refreshing, !showDiscard else { return }
        perform("update-confirm", ["hidden": String(hidden)])
    }
    var workLabel: String {
        switch pending {
        case "update-confirm": return t("Preparing to restart…", "正在准备重启…")
        case "reserve", "configure": return t("Saving…", "正在保存…")
        case "pair": return t("Pairing…", "正在配对…")
        case "github-connect", "app-connect": return t("Connecting to GitHub…", "正在连接 GitHub…")
        case "check-runtime", "check-connections": return t("Checking…", "正在检查…")
        default: return t("Working…", "正在处理…")
        }
    }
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
        guard section != self.section else { return }
        if (self.section == .repository && repositoryEdited) || draftSection == .connection {
            destination = section
            showDiscard = true
            return
        }
        self.section = section
    }

    func discardAndNavigate() {
        guard let next = destination else { return }
        repositoryEdited = false
        #if SPAREMILL_RUNNER
        pairingHasSecret = false
        #else
        if let snapshot = deferredStatus {
            lastCommand = ""
            result = [:]
            status = snapshot
            datasets = deferredData ?? [:]
            externalRepository = nil
            deferredStatus = nil
            deferredData = nil
        }
        #endif
        destination = nil
        navigate(next)
    }

    func perform(_ command: String, _ fields: [String: String] = [:]) {
        guard !busy else { return }
        #if SPAREMILL_RUNNER
        if runnerEdits.hasChanges && (command == "start" || command == "retry-resume" ||
            (command == "pair" && fields["share"] == "start")) {
            requestedStart = StartRequest(command: command, fields: fields)
            showStartChoice = true
            return
        }
        #endif
        submit(command, fields)
    }

    private func submit(_ command: String, _ fields: [String: String]) {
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

    func refresh(manual: Bool = false) {
        guard !refreshing, pending == nil else { return }
        manualRefresh = manual
        refreshing = true
        send("refresh", [:])
    }

    func receive(_ reply: [String: Any]) {
        if let lang = reply["language"] as? String { chinese = lang.hasPrefix("zh") }
        guard let command = reply["command"] as? String, !command.isEmpty else { return }
        if command == "refresh" {
            refreshing = false
            manualRefresh = false
        }
        disconnected = reply["disconnected"] as? Bool == true
        serviceNotice = reply["service_notice"] as? String ?? ""
        if disconnected {
            if pending == command {
                #if SPAREMILL_RUNNER
                afterSave = nil
                #endif
                pending = nil
                pendingRepository = nil
                errorMessage = t("The service did not confirm this action. Check its result before trying again.", "后台未确认这次操作。请先核对结果，再决定是否重试。")
            }
            return
        }
        if let snapshot = reply["status"] as? [String: Any], !snapshot.isEmpty {
            #if !SPAREMILL_RUNNER
            if repositoryEdited, section == .repository,
               status["connection_id"] as? String != snapshot["connection_id"] as? String {
                externalRepository = snapshot["repository"] as? String ?? ""
                deferredStatus = snapshot
                deferredData = reply["datasets"] as? [String: [String: Any]]
                if pending == command {
                    pending = nil
                    pendingRepository = nil
                    errorMessage = reply["error"] as? String ?? t("Check the original repository before retrying.", "请先核对原仓库的操作结果。")
                }
                return
            }
            externalRepository = nil
            deferredStatus = nil
            deferredData = nil
            #endif
            if role == "coordinator", status["connection_id"] as? String != snapshot["connection_id"] as? String {
                // Workflow links, previous YAML and queue rows belong to one repository.
                lastCommand = ""
                result = [:]
                datasets = [:]
            }
            lastUpdated = Date()
            status = snapshot
            #if SPAREMILL_RUNNER
            runnerEdits.sync(snapshot)
            #endif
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
            if !error.isEmpty { errorMessage = error }
        } else if pending == command {
            pending = nil
            errorMessage = error
            let previous = pendingRepository
            pendingRepository = nil
            #if SPAREMILL_RUNNER
            if command == "reserve", let request = afterSave {
                afterSave = nil
                guard error.isEmpty else { return }
                // sync() above reconciles the draft with the service's reply.
                // A stale reply or conflicting edit must not authorize a start.
                guard let saved = reply["status"] as? [String: Any], saved["reserve_cpu"] != nil,
                      saved["reserve_memory_mib"] != nil, !runnerEdits.hasChanges, !runnerEdits.conflict else {
                    errorMessage = t("Check the saved limits before starting.", "请先确认资源设置已保存，再开始共享。")
                    return
                }
                submit(request.command, request.fields)
                return
            }
            #endif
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
                #if !SPAREMILL_RUNNER
                if command == "invite-copy" {
                    coordinatorCopyInvitation(result)
                    result = result.filter { $0.key == "id" }
                }
                #endif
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
    var guideURL: URL {
        let section = role == "runner" ? t("share-a-computer", "员工怎样共享") : t("set-up-the-coordinator", "管理员只需设置一次")
        let page = chinese ? "/blob/main/README.zh-CN.md" : "/blob/main/README.md"
        return URL(string: "https://github.com/rx1223/sparemill\(page)#\(section)")!
    }

    var videoURL: URL {
        URL(string: "https://rx1223.github.io/sparemill/watch/\(chinese ? "zh" : "en")/#t=\(role == "runner" ? 32 : 4)")!
    }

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
    private var upstreamPaused: Bool { !runner && item.record["github_paused"] as? Bool == true }

    private var status: String {
        if item.draining { return model.t("Disconnecting after cleanup", "回收后断开") }
        if upstreamPaused {
            return item.paused ? model.t("Repository and GitHub connection paused", "仓库和 GitHub 连接均已暂停")
                               : model.t("Blocked by paused GitHub connection", "GitHub 连接已暂停，暂不派单")
        }
        if item.paused { return item.busy ? model.t("Pausing after this job", "当前任务完成后暂停") : model.t("Paused", "已暂停") }
        if item.busy { return model.t("In use", "使用中") }
        if runner {
            switch item.record["coordinator_state"] as? String {
            case "connected": return model.t("Connected", "已连接")
            case "access_denied": return model.t("New invitation needed", "需要新邀请")
            case "unreachable": return model.t("Unreachable", "无法连接")
            case "unexpected_response": return model.t("Unexpected response", "响应异常")
            default: return model.t("Checking connection", "正在检查连接")
            }
        }
        if item.record["pool_id"] as? String == "none" { return model.t("Waiting for pool", "等待分配 Runner 池") }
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
                if upstreamPaused {
                    Button(model.t("Manage Connection…", "管理连接…")) { model.navigate(.github) }
                } else {
                    Button(item.paused ? model.t("Resume", "恢复") : model.t("Pause", "暂停")) {
                        model.connectionAction(item.paused ? "resume" : "pause", item)
                    }
                }
                Menu {
                    if upstreamPaused {
                        Button(item.paused ? model.t("Resume repository only", "仅恢复仓库") : model.t("Pause repository", "暂停仓库")) {
                            model.connectionAction(item.paused ? "resume" : "pause", item)
                        }
                    }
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

#if SPAREMILL_RUNNER
private struct ResourcesSidebarLabel: View {
    @ObservedObject var edits: RunnerResourceEdits
    let chinese: Bool
    var body: some View {
        let item = NativeSection.resources
        Label(item.title(chinese), systemImage: item.symbol)
            .badge(edits.hasChanges ? Text("●") : nil)
            .accessibilityValue(edits.hasChanges ? (chinese ? "未保存" : "Unsaved changes") : "")
    }
}
#endif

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
                    #if SPAREMILL_RUNNER
                    rows([.overview])
                    ResourcesSidebarLabel(edits: model.runnerEdits, chinese: model.chinese).tag(NativeSection.resources)
                    rows([.connection])
                    #else
                    rows([.overview, .jobs])
                    #endif
                }
                if model.role == "coordinator" {
                    Section(model.t("Management", "管理")) { rows([.github, .repository, .pools, .devices]) }
                }
                Section(model.t("Settings", "设置")) { rows([.general, .updates]) }
            }
            .listStyle(.sidebar)
            .alert(model.role == "runner" ? model.t("Clear the invitation?", "清除已填写的邀请？") :
                model.t("Discard repository changes?", "放弃未保存的仓库修改？"), isPresented: $model.showDiscard) {
                Button(model.t("Keep Editing", "继续编辑"), role: .cancel) {}
                Button(model.t("Discard Changes", "放弃修改"), role: .destructive) { model.discardAndNavigate() }
            } message: {
                Text(model.role == "runner"
                     ? model.t("Leaving clears the invitation code. The device name and address will stay in this window.", "离开将清除邀请码。此窗口会保留设备名称和地址。")
                     : model.t("Changes to this repository will be lost, including any token you entered.", "将丢弃此仓库的未保存修改，包括刚输入的令牌。"))
            }
            #if SPAREMILL_RUNNER
            .alert(model.t("Use your new limits?", "使用修改后的资源设置？"), isPresented: $model.showStartChoice) {
                if model.canSaveAndStart {
                    Button(model.t("Save and Start", "保存并开始")) { model.resolveStart(save: true) }
                }
                Button(model.t("Use Saved Settings", "使用原设置")) { model.resolveStart(save: false) }
                Button(model.t("Cancel", "取消"), role: .cancel) { model.resolveStart(save: nil) }
            } message: {
                Text(model.canSaveAndStart
                     ? model.t("Resources & Schedule has unsaved changes. Using saved settings leaves the draft for later.", "资源与时段有未保存的修改。使用原设置会保留草稿。")
                     : model.t("Review the invalid or conflicting settings in Resources & Schedule, or start with the last saved settings.", "请先到「资源与时段」检查无效或冲突的设置，或按原设置开始共享。"))
            }
            #endif
            .navigationSplitViewColumnWidth(min: 162, ideal: 205, max: 260)
        } detail: {
            VStack(alignment: .leading, spacing: 0) {
                if model.disconnected {
                    HStack {
                        Label(model.t("Reconnecting to the local service…", "正在重新连接本机服务…"), systemImage: "arrow.triangle.2.circlepath")
                        Spacer()
                        Button(model.t("Try Again", "立即重试")) { model.refresh(manual: true) }
                            .disabled(model.refreshing)
                    }.padding(12)
                    Divider()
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
                #if !SPAREMILL_RUNNER
                if let changed = model.externalRepository {
                    VStack(alignment: .leading, spacing: 8) {
                        Text(model.t("The repository changed elsewhere. Your draft is still here.", "其他窗口或命令行切换了仓库，当前草稿已保留。"))
                        HStack {
                            Button(model.t("Return to ", "返回 ") + (model.status["repository"] as? String ?? "")) {
                                model.resumeEditingRepository()
                            }.disabled(model.busy)
                            Button(model.t("Discard and switch…", "放弃草稿并切换…"), role: .destructive) {
                                model.discardForExternalChange()
                            }
                            Text(changed).lineLimit(1).truncationMode(.middle).foregroundStyle(.secondary)
                        }
                    }.padding(12).frame(maxWidth: .infinity, alignment: .leading)
                    Divider()
                }
                #endif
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
                        LoginSettings(model: model)
                        Section(model.t("About", "关于")) {
                            LabeledContent(model.t("Version", "版本"), value: model.version)
                            Link(model.t("Quick start guide", "上手指南"), destination: model.guideURL)
                            Link(model.t("Watch the walkthrough", "观看上手演示"), destination: model.videoURL)
                        }
                        Section {
                            Label(model.t("Closing this window keeps SpareMill running in the menu bar.", "关闭窗口后，余力仍会在菜单栏运行。"), systemImage: "menubar.rectangle")
                        }
                    }.formStyle(.grouped)
                } else {
                    #if SPAREMILL_RUNNER
                    NativeRunnerView(model: model, section: model.section)
                    #else
                    NativeCoordinatorView(model: model, section: model.section)
                        .disabled(model.externalRepository != nil)
                    #endif
                }
            }
            .frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .topLeading)
            .disabled(model.preparingRestart)
            .navigationTitle(model.section.title(model.chinese))
            .toolbar {
                if model.section != .general && model.section != .updates {
                    ToolbarItem(placement: .primaryAction) {
                        HStack(spacing: 8) {
                            if model.performingAction {
                                ProgressView().controlSize(.small)
                                Text(model.workLabel).font(.callout)
                            } else if let date = model.lastUpdated, !model.disconnected {
                                Text(date, format: .dateTime.hour().minute().second()).font(.caption.monospacedDigit()).foregroundStyle(.secondary)
                                    .help(model.t("Last local status update", "上次刷新本机状态"))
                            }
                            Button { model.refresh(manual: true) } label: {
                                if model.manualRefresh {
                                    ProgressView().controlSize(.small)
                                } else {
                                    Label(model.t("Refresh", "刷新"), systemImage: "arrow.clockwise")
                                }
                            }
                            .disabled(model.refreshing || model.performingAction)
                            .accessibilityLabel(model.t("Refresh status", "刷新状态"))
                            .keyboardShortcut("r", modifiers: .command)
                            .help(model.t("Refresh status", "刷新状态"))
                        }
                    }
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
        let switching = (state["version"] as? String).map { $0 != model.version } ?? false
        let available = !switching && state["available"] as? Bool == true
        let staged = state["staged"] as? Bool == true
        let postponed = state["postponed"] as? Bool == true
        let limited = state["rate_limited"] as? Bool == true
        let automatic = state["automatic"] as? Bool == true
        let candidate = state["candidate"] as? String ?? ""
        Form {
            Section(model.t("Software Updates", "软件更新")) {
                LabeledContent(model.t("Installed version", "已安装版本"), value: model.version)
                Link(model.t("SpareMill releases on GitHub", "在 GitHub 查看余力发布记录"),
                     destination: URL(string: "https://github.com/rx1223/sparemill/releases")!)
                Toggle(model.t("Automatically update when idle", "空闲时自动更新"), isOn: Binding(get: { automatic }, set: { model.perform("update-auto", ["enabled": String($0)]) }))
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
                        if !candidate.isEmpty && !checking {
                            Button(model.t("Install When Idle", "空闲时安装")) {
                                model.perform("update-install", ["version": candidate])
                            }.buttonStyle(.borderedProminent).disabled(!available || limited || model.busy)
                        }
                        Button(model.t("Check for Updates", "检查更新")) { model.perform("update-probe") }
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
                    LabeledContent(label, value: String(next.prefix(16)))
                }
                if switching {
                    Text(model.t("Update controls will be available once the background service finishes upgrading.",
                                 "后台服务升级完成后即可操作软件更新。")).foregroundStyle(.secondary)
                } else if available {
                    if automatic {
                        Text(model.t("Checks on launch and about every six hours. You have 20 seconds to postpone an idle restart.",
                                     "启动后及此后约每 6 小时自动检查。空闲重启前有 20 秒可推迟。"))
                            .font(.callout).foregroundStyle(.secondary)
                    }
                    Text(model.role == "runner"
                         ? model.t("Installation pauses new jobs on this Mac. After jobs and cleanup finish, Runner restarts and restores your sharing preference.",
                                   "安装时本机暂停接新任务。任务和清理完成后，共享端会重启并恢复原来的共享状态。")
                         : model.t("Installation pauses new assignments across all repositories. Coordinator restarts after jobs and cleanup finish.",
                                   "安装时所有仓库暂停派发新任务。任务和清理完成后，管理端会重启。"))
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

#if SPAREMILL_RUNNER
// The numbers below are local hardware estimates. Only the worker decides
// whether it may accept a specific job or contact another team.
struct RunnerCapacitySection: View {
    @ObservedObject var model: NativePanelModel

    private func t(_ en: String, _ zh: String) -> String { model.t(en, zh) }
    private func gib(_ mib: Int) -> String {
        String(format: "%.1f", floor(Double(mib) * 10 / 1024) / 10)
    }

    var body: some View {
        let info = model.status["vm_capacity"] as? [String: Any]
        Section(t("Local capacity", "本机容量")) {
            if model.disconnected {
                Text(t("Waiting for current capacity…", "正在等待最新容量信息…")).foregroundStyle(.secondary)
            } else if model.status["capacity_known"] as? Bool == true {
                // Remaining() is zero by design once the parallel limit is
                // reached. Those zeros say nothing about host utilization.
                let full = info?["limit"] as? String == "parallel" && info?["additional"] as? Int == 0
                let smart = model.status["sharing"] as? [String: Any]
                let inactive = smart == nil && model.status["smart_sharing"] as? Bool == true
                if let smart {
                    smartCapacity(smart)
                } else if inactive {
                    let cpu = max(0, number("total_cpu") - number("reserve_cpu"))
                    let memory = max(0, number("total_memory_mib") - number("reserve_memory_mib"))
                    LabeledContent(t("Smart Sharing limit", "智能共享上限"), value: "\(cpu) vCPU · \(gib(memory)) GiB")
                    Text(t("Live capacity appears when sharing starts.", "开始共享后会显示实时可用资源。"))
                        .font(.callout).foregroundStyle(.secondary)
                } else if !full {
                    LabeledContent {
                        Text(t("\(number("shareable_cpu")) of \(number("total_cpu")) cores available", "\(number("total_cpu")) 核中还可用 \(number("shareable_cpu")) 核")).monospacedDigit()
                    } label: { Label(t("CPU available to share", "还可共享的 CPU"), systemImage: "cpu") }
                    LabeledContent {
                        Text("\(gib(number("shareable_memory_mib"))) / \(gib(number("total_memory_mib"))) GiB").monospacedDigit()
                    } label: { Label(t("Memory available to share", "还可共享的内存"), systemImage: "memorychip") }
                }
                if let info, !inactive { estimate(info) }
                Button(t("Resources & Schedule…", "资源与时段…")) { model.navigate(.resources) }
            } else {
                Text(t("Couldn’t read Mac capacity. Try refreshing.", "暂时无法读取本机容量，请刷新重试。"))
                    .foregroundStyle(.secondary)
            }
        }
    }

    @ViewBuilder private func smartCapacity(_ smart: [String: Any]) -> some View {
        let hasWarm = (LocalRunnerActivity(model.status["local_activity"])?.warmVMs ?? 0) > 0
        let limit = "\(smart["max_cpus"] as? Int ?? 0) vCPU · \(gib(smart["max_memory_mib"] as? Int ?? 0)) GiB"
        let offer = "\(smart["cpus"] as? Int ?? 0) vCPU · \(gib(smart["memory_mib"] as? Int ?? 0)) GiB"
        LabeledContent {
            Text(limit).monospacedDigit()
        } label: { Label(t("Smart Sharing limit", "智能共享上限"), systemImage: "slider.horizontal.3") }
        LabeledContent {
            Text(offer).monospacedDigit().fontWeight(.medium)
        } label: { Label(hasWarm ? t("Free outside Warm Pool", "预热池外可用") : t("Available now", "当前可用"), systemImage: "gauge.with.dots.needle.50percent") }
        if let reason = model.status["sharing_reason"] as? String, !reason.isEmpty {
            Label(reason, systemImage: "info.circle").font(.callout).foregroundStyle(.secondary)
        }
    }

    private func number(_ key: String) -> Int { model.status[key] as? Int ?? 0 }

    @ViewBuilder private func estimate(_ info: [String: Any]) -> some View {
        let known = info["disk_known"] as? Bool == true
        let free = info["disk_free_mib"] as? Int ?? 0
        let needed = info["disk_required_gib"] as? Int ?? 0
        let extra = info["additional"] as? Int ?? 0
        let active = info["active"] as? Int ?? 0
        let limit = info["limit"] as? String ?? ""
        let cpu = info["example_cpu"] as? Int ?? 2
        let mem = (info["example_memory_mib"] as? Int ?? 3072) / 1024
        let storageLimited = limit == "disk" && extra == 0
        LabeledContent {
            Text(known ? t("\(gib(free)) GiB free", "可用 \(gib(free)) GiB") : t("Unknown", "未知"))
                .foregroundStyle(storageLimited ? Color.orange : Color.primary).monospacedDigit()
        } label: { Label(t("VM storage", "虚拟机存储"), systemImage: "internaldrive") }
        if known {
            LabeledContent {
                Text("\(extra)").fontWeight(.semibold).monospacedDigit()
            } label: {
                Label(t("New VMs at \(cpu) vCPU · \(mem) GiB each", "按每台 \(cpu) 核、\(mem) GiB 估算可新建"), systemImage: "square.stack.3d.up")
            }
            if let local = LocalRunnerActivity(model.status["local_activity"]), local.warmVMs > 0 {
                Text(local.warmReady > 0
                    ? t("\(local.warmReady) prewarmed and ready. Eligible jobs can reuse these VMs or reclaim their slots.",
                        "另有 \(local.warmReady) 台预热就绪。符合条件的任务可直接复用或回收其名额。")
                    : t("Warm Pool is preparing VMs within your sharing limits.", "预热池正在使用共享额度准备虚拟机。"))
                    .font(.callout).foregroundStyle(.secondary)
            }
        }
        if !known {
            Label(t("Can’t verify free space on the Multipass volume. Check that the drive is connected.",
                    "无法读取 Multipass 存储卷的可用空间，请检查该磁盘是否已连接。"), systemImage: "exclamationmark.triangle")
        } else if limit == "disk" {
            diskExplanation(info, needed: needed, extra: extra, active: active)
        } else if extra == 0 {
            if limit == "load" {
                Text(t("Smart Sharing will accept new jobs when the load drops. Running jobs keep their resources.",
                       "负载恢复后会自动接单。正在运行的任务保留原来的资源。"))
            } else if limit == "parallel" && (LocalRunnerActivity(model.status["local_activity"])?.warmVMs ?? 0) == 0 {
                Text(t("At the parallel VM limit. Another VM can start after cleanup.",
                       "已达到并发上限，回收完成后才能再开虚拟机。"))
            } else if (limit == "cpu" || limit == "memory") && model.status["sharing_reason"] == nil {
                Text(limit == "cpu"
                     ? t("Too few CPU cores for this size. Smaller jobs may still fit.", "剩余 CPU 不够运行此规格，较小的任务仍可能接入。")
                     : t("Too little memory for this size. Smaller jobs may still fit.", "剩余内存不够运行此规格，较小的任务仍可能接入。"))
            }
        }
        if active > 0, limit != "load", let state = info["offer_state"] as? String, let message = offerMessage(state) {
            Label(message, systemImage: "pause.circle").font(.callout)
        }
    }

    private func offerMessage(_ state: String) -> String? {
        switch state {
        case "waiting_for_load": return t("Smart Sharing will accept more jobs when the load drops. Active jobs keep running.",
                                           "负载恢复后，智能共享会自动接单。正在运行的任务不受影响。")
        case "waiting_for_power": return t("Connect power to accept more jobs.", "接通电源后才会接新任务。")
        case "waiting_for_idle": return t("New jobs wait until this Mac is idle.", "等待本机空闲后再接单。")
        case "waiting_for_schedule": return t("Outside sharing hours. Current jobs will finish.", "当前不在共享时段，已接任务会继续完成。")
        case "waiting_for_connection": return t("Resume a team to accept more jobs.", "恢复一个团队连接后才能接新任务。")
        default: return nil
        }
    }

    @ViewBuilder private func diskExplanation(_ info: [String: Any], needed: Int, extra: Int, active: Int) -> some View {
        let perVM = info["disk_per_vm_gib"] as? Int ?? 0
        let reserve = info["host_reserve_gib"] as? Int ?? 0
        let target = needed + extra * perVM
        let count = active + extra + 1
        VStack(alignment: .leading, spacing: 6) {
            let free = info["disk_free_mib"] as? Int ?? 0
            let shortfall = String(format: "%.1f", ceil(Double(max(0, target * 1024 - free)) * 10 / 1024) / 10)
            Label(t("VM \(count) needs \(target) GiB free (\(shortfall) GiB more).",
                    "开启第 \(count) 台虚拟机需要 \(target) GiB 可用空间，还差 \(shortfall) GiB。"),
                  systemImage: extra == 0 ? "exclamationmark.triangle.fill" : "info.circle")
                .foregroundStyle(extra == 0 ? Color.orange : Color.secondary)
            Text(t("Runner allows up to \(perVM) GiB per VM, plus \(reserve) GiB for this Mac. Space is checked again automatically.",
                   "每台虚拟机按最多 \(perVM) GiB 计算，另为本机保留 \(reserve) GiB。共享端会自动复查空间。"))
                .foregroundStyle(.secondary)
            Button(t("Show Storage Settings…", "打开储存空间设置…")) {
                if let url = URL(string: "x-apple.systempreferences:com.apple.settings.Storage") {
                    if !NSWorkspace.shared.open(url) {
                        model.errorMessage = t("Open System Settings → General → Storage.", "请打开「系统设置 → 通用 → 储存空间」。")
                    }
                }
            }
        }.font(.callout).fixedSize(horizontal: false, vertical: true)
    }
}
#endif

private struct LoginSettings: View {
    @ObservedObject var model: NativePanelModel
    @State private var status = SMAppService.mainApp.status
    private var customProfile: Bool { DesktopLaunch.isCustomProfile(CommandLine.arguments, role: model.role) }
    private var sharing: Bool { model.status["share_at_login"] as? Bool == true }

    var body: some View {
        Section(model.t("Login", "登录")) {
            Toggle(model.t("Open at Login", "登录时打开"), isOn: Binding(
                get: { status == .enabled }, set: setLogin
            ))
            .disabled(customProfile || model.busy || status == .requiresApproval)
            if customProfile {
                Text(model.t("Open the app with its default profile to change login settings.",
                             "请用默认配置打开应用，再修改登录设置。"))
            } else if status == .requiresApproval {
                Button(model.t("Allow in System Settings…", "前往系统设置允许…")) {
                    SMAppService.openSystemSettingsLoginItems()
                }
            } else {
                Text(model.t("Start in the menu bar without opening a window.", "登录后在菜单栏运行，不打开窗口。"))
                    .font(.callout).foregroundStyle(.secondary)
            }
            #if SPAREMILL_RUNNER
            let paired = model.status["paired"] as? Bool == true
            Toggle(model.t("Share at Login", "登录后自动共享"), isOn: Binding(
                get: { sharing },
                set: { model.perform("login-policy", ["enabled": String($0)]) }
            )).disabled(customProfile || model.busy || (!sharing && (status != .enabled || !paired)))
            Text(!paired ? model.t("Pair with a Coordinator first.", "请先与管理端配对。") :
                 status != .enabled ? model.t("Enable Open at Login to start sharing when you sign in.", "请先开启「登录时打开」，才会在登录时共享。") :
                 model.t("Uses your resource limits and schedule. Pausing without a timer turns this off.",
                         "遵循资源上限和共享时段。手动暂停且不设恢复时间会关闭此选项。"))
                .font(.callout).foregroundStyle(.secondary)
            #endif
        }
        .onAppear { status = SMAppService.mainApp.status }
        .onReceive(NotificationCenter.default.publisher(for: NSApplication.didBecomeActiveNotification)) { _ in
            status = SMAppService.mainApp.status
        }
    }

    private func setLogin(_ enabled: Bool) {
        let service = SMAppService.mainApp
        defer { status = service.status }
        do {
            if enabled {
                try service.register()
            } else {
                try service.unregister()
                if sharing { model.perform("login-policy", ["enabled": "false"]) }
            }
        } catch {
            model.errorMessage = model.t("Couldn’t change the login item. ", "无法修改登录项。") + error.localizedDescription
        }
    }
}

import AppKit
import SwiftUI
import ServiceManagement

@MainActor
final class SpareMillMenu: NSObject, NSApplicationDelegate, NSMenuDelegate {
    private let menu = NSMenu()
    private let status = NSMenuItem(title: "SpareMill", action: nil, keyEquivalent: "")
    private let detail = NSMenuItem(title: "", action: nil, keyEquivalent: "")
    private var actions: [String: NSMenuItem] = [:]
    private var statusItem: NSStatusItem?
    private var timer: Timer?
    private var loginPending = false
    private var notice = UpdateNotice()
    private let reminder = UpdateReminder()
    private var reminderTimer: Timer?
    #if SPAREMILL_RUNNER
    private let role = "runner"
    private let activityLine = NSMenuItem(title: "", action: nil, keyEquivalent: "")
    private let warmLine = NSMenuItem(title: "", action: nil, keyEquivalent: "")
    private let allocationLine = NSMenuItem(title: "", action: nil, keyEquivalent: "")
    private var localActivity: LocalRunnerActivity?
    private var menuOpen = false
    private var elapsedTimer: Timer?
    #else
    private let role = "coordinator"
    #endif
    private var bridge: Process?
    private var bridgeInput: FileHandle?
    private var bridgeEnded = false
    private var quitting = false
    private var activeWork = 0
    private var confirmingQuit = false
    private var receivedState = false
    private var language = "en"
    private lazy var model = NativePanelModel(role: role) { [weak self] command, fields in
        self?.sendCommand(command, fields)
    }
    private var panel: NativePanelWindow?
    private var chinese: Bool { language.hasPrefix("zh") }
    private var appName: String {
        role == "runner" ? (chinese ? "余力共享端" : "SpareMill Runner") : (chinese ? "余力管理端" : "SpareMill Coordinator")
    }

    func applicationDidFinishLaunching(_ notification: Notification) {
        let login = DesktopLaunch.isLogin(NSAppleEventManager.shared().currentAppleEvent,
                                          enabled: SMAppService.mainApp.status == .enabled,
                                          arguments: CommandLine.arguments)
        loginPending = login && role == "runner"
        menu.autoenablesItems = false
        menu.delegate = self
        status.isEnabled = false
        detail.isEnabled = false
        menu.addItem(status)
        let item = NSStatusBar.system.statusItem(withLength: NSStatusItem.variableLength)
        item.button?.title = "SpareMill"
        item.menu = menu
        statusItem = item
        rebuildMenu()
        configureMainMenu()
        guard launchBridge() else { return }
        if login || CommandLine.arguments.contains("--no-browser") { send("status") }
        else { showPanel() }
        let timer = Timer(timeInterval: 6, repeats: true) { [weak self] _ in
            MainActor.assumeIsolated {
                guard let self, !self.quitting else { return }
                if self.panel?.window.isVisible == true { self.model.refresh() }
                else { self.send("status") }
            }
        }
        RunLoop.main.add(timer, forMode: .common)
        self.timer = timer
    }

    private func launchBridge() -> Bool {
        let child = Process()
        guard let executable = Bundle.main.executableURL else {
            bridgeDidEnd()
            return false
        }
        child.executableURL = executable.deletingLastPathComponent().appendingPathComponent("sparemill-" + role)
        var arguments = ["--desktop-bridge"]
        if let i = CommandLine.arguments.firstIndex(of: "--data-dir"), i + 1 < CommandLine.arguments.count {
            arguments += ["--data-dir", CommandLine.arguments[i + 1]]
        }
        child.arguments = arguments
        if let i = CommandLine.arguments.firstIndex(of: "--resume-update"), i + 1 < CommandLine.arguments.count {
            var environment = ProcessInfo.processInfo.environment
            environment["SPAREMILL_UPDATE_HANDOFF"] = CommandLine.arguments[i + 1]
            child.environment = environment
        }
        let input = Pipe()
        let output = Pipe()
        child.standardInput = input
        child.standardOutput = output
        do { try child.run() } catch {
            bridgeDidEnd()
            return false
        }
        self.bridge = child
        bridgeInput = input.fileHandleForWriting
        let reader = output.fileHandleForReading
        DispatchQueue.global(qos: .utility).async {
            var buffer = Data()
            while true {
                let chunk = reader.availableData
                if chunk.isEmpty { break }
                buffer.append(chunk)
                while let newline = buffer.firstIndex(of: 10) {
                    let line = buffer[..<newline]
                    if let state = (try? JSONSerialization.jsonObject(with: line)) as? [String: Any] {
                        RunLoop.main.perform(inModes: [.default, .eventTracking, .modalPanel]) { MainActor.assumeIsolated { self.apply(state) } }
                    }
                    buffer.removeSubrange(...newline)
                }
                if buffer.count > 8 * 1024 * 1024 { break }
            }
            RunLoop.main.perform(inModes: [.default, .eventTracking, .modalPanel]) { MainActor.assumeIsolated { self.bridgeDidEnd() } }
        }
        return true
    }

    private func bridgeDidEnd() {
        bridgeEnded = true
        stopReminder()
        timer?.invalidate()
        #if SPAREMILL_RUNNER
        elapsedTimer?.invalidate()
        #endif
        try? bridgeInput?.close()
        bridgeInput = nil
        if quitting { NSApp.reply(toApplicationShouldTerminate: true); return }
        if !receivedState && !CommandLine.arguments.contains("--no-browser") {
            NSApp.setActivationPolicy(.regular)
            NSApp.activate(ignoringOtherApps: true)
            let alert = NSAlert()
            alert.messageText = appName
            alert.informativeText = "The local service could not start. Close any older instance of this app and reopen it."
            alert.runModal()
        }
        NSApp.terminate(nil)
    }

    private func apply(_ state: [String: Any]) {
        guard state["role"] as? String == role else { return }
        receivedState = true
        if let newLanguage = state["language"] as? String, language != newLanguage {
            language = newLanguage
            rebuildMenu()
            configureMainMenu()
            panel?.window.title = appName
        }
        let disconnected = state["disconnected"] as? Bool == true
        model.receive(state)
        if !disconnected {
            activeWork = state["active_work"] as? Int ?? 0
        }
        status.title = disconnected ? model.t("Reconnecting…", "正在重新连接…") : (state["label"] as? String ?? appName)
        if disconnected, quitting, state["command"] as? String == "quit" {
            quitting = false
            NSApp.reply(toApplicationShouldTerminate: false)
        }
        detail.title = state["service_notice"] as? String ?? state["detail"] as? String ?? ""
        if !disconnected && state["service_notice"] == nil && state["update_ready"] as? Bool != true {
            #if SPAREMILL_RUNNER
            if activeWork > 0 {
                switch state["offer_state"] as? String {
                case "waiting_for_load": detail.title = model.t("Smart Sharing is waiting for load to drop. Current jobs continue.", "智能共享正在等待负载回落，已有任务会继续完成。")
                case "waiting_for_disk": detail.title = model.t("More VMs need free space. Open Overview for details.", "磁盘空间不足，无法再开虚拟机。请查看「概览」。")
                case "waiting_for_schedule": detail.title = model.t("Current jobs continue outside sharing hours.", "当前不在共享时段，已有任务会继续完成。")
                case "waiting_for_idle": detail.title = model.t("Waiting for this Mac to be idle before taking more jobs.", "本机空闲后才会继续接单。")
                case "waiting_for_power": detail.title = model.t("Plug in to accept more jobs.", "接通电源后才能继续接单。")
                default: break
                }
            }
            #endif
        }
        detail.isHidden = detail.title.isEmpty
        statusItem?.button?.toolTip = [appName, status.title, detail.title].filter { !$0.isEmpty }.joined(separator: "\n")
        #if !SPAREMILL_RUNNER
        if let button = statusItem?.button, button.image != nil {
            button.imagePosition = activeWork > 0 && !disconnected ? .imageLeading : .imageOnly
            button.title = activeWork > 0 && !disconnected ? String(activeWork) : ""
        }
        #endif
        #if SPAREMILL_RUNNER
        let retry = state["resume_pending"] as? Bool == true
        if retry, let raw = state["resume_retry_at"] as? String, let time = RunnerDate.parse(raw) {
            status.title += " · " + time.formatted(date: .omitted, time: .standard)
        }
        let mayStart = state["can_start"] as? Bool == true
        let mayPause = state["can_pause"] as? Bool == true
        let timedPause = state["can_set_timer"] as? Bool == true
        func offer(_ key: String, _ allowed: Bool) {
            actions[key]?.isHidden = !allowed || disconnected
            actions[key]?.isEnabled = allowed && !model.busy
        }
        offer("start", !retry && mayStart)
        offer("retry-resume", retry && mayStart)
        offer("cancel-resume", retry && mayPause)
        offer("pause", !retry && mayPause)
        actions["pause"]?.title = state["share_at_login"] as? Bool == true
            ? model.t("Pause and turn off Share at Login", "保持暂停并关闭登录后自动共享")
            : model.t("Pause until I resume", "暂停到手动恢复")
        for key in ["pause-short", "pause-hour", "pause-tomorrow"] { offer(key, timedPause) }
        localActivity = disconnected ? nil : LocalRunnerActivity(state["local_activity"])
        // Lightweight menu responses do not carry a full overview snapshot.
        if state["status"] == nil, !model.status.isEmpty {
            model.status["local_activity"] = disconnected ? nil : state["local_activity"]
        }
        updateActivity()
        #endif
        let command = state["command"] as? String ?? ""
        let currentService = !disconnected && state["service_version"] as? String == model.version
        if loginPending, currentService, ["status", "refresh"].contains(command) {
            loginPending = false
            if SMAppService.mainApp.status == .enabled { send("login-start") }
        }
        if !currentService || ["update-later", "update-auto", "update-confirm"].contains(command) {
            notice.receive(nil, manual: false, ready: false, now: 0)
            stopReminder()
        } else if ["refresh", "status", "update-resume"].contains(command) {
            notice.receive(state["update_target"] as? String, manual: state["update_manual"] as? Bool == true,
                           ready: state["update_ready"] as? Bool == true, now: ProcessInfo.processInfo.systemUptime)
            refreshReminder()
        }
        if !model.errorMessage.isEmpty, panel?.window.isVisible != true,
           let command = state["command"] as? String, ["start", "pause", "retry-resume", "cancel-resume"].contains(command) {
            showPanel(.overview)
        }
    }

    private func stopReminder() {
        reminderTimer?.invalidate()
        reminderTimer = nil
        reminder.hide()
    }

    private func refreshReminder() {
        guard let target = notice.target, !bridgeEnded, !quitting, !model.preparingRestart else {
            stopReminder()
            return
        }
        let blocked = confirmingQuit || model.busy || model.hasUnsavedEdits || model.showDiscard ||
            panel?.window.attachedSheet != nil || activeWork != 0
        switch notice.action(now: ProcessInfo.processInfo.systemUptime, blocked: blocked) {
        case .hidden:
            stopReminder()
        case .confirm:
            // The service rechecks the drain after AppKit has locked editing.
            model.confirmRestartIfIdle(hidden: panel?.window.isVisible != true)
            if model.preparingRestart { stopReminder() }
        case .remind(let seconds):
            reminder.show(role: role, chinese: chinese, version: target, busy: activeWork > 0, draft: model.draftSection,
                          seconds: seconds, manual: notice.manual, onUpdate: { [weak self] in
                guard let self, self.notice.target == target else { return }
                if self.notice.manual {
                    self.notice.dismiss()
                    self.stopReminder()
                    self.showPanel(.updates)
                } else if let draft = self.model.draftSection {
                    self.showPanel(draft)
                } else {
                    self.notice.approve()
                    self.refreshReminder()
                }
            }, onLater: { [weak self] in
                guard let self, self.notice.target == target else { return }
                if !self.notice.manual { self.send("update-later") }
                self.notice.dismiss()
                self.stopReminder()
            })
            if seconds == nil {
                reminderTimer?.invalidate()
                reminderTimer = nil
            } else if reminderTimer == nil {
                let timer = Timer(timeInterval: 1, repeats: true) { [weak self] _ in MainActor.assumeIsolated { self?.refreshReminder() } }
                RunLoop.main.add(timer, forMode: .common)
                reminderTimer = timer
            }
        }
    }

    private func showPanel(_ section: NativeSection? = nil) {
        if let section, panel?.window.attachedSheet == nil { model.navigate(section) }
        if panel == nil { panel = NativePanelWindow(name: appName, model: model) }
        panel?.bringForward()
        model.refresh()
    }

    private func rebuildMenu() {
        let isRunner = role == "runner"
        let name = appName
        menu.removeAllItems()
        actions.removeAll()
        menu.addItem(status)
        #if SPAREMILL_RUNNER
        for line in [activityLine, warmLine, allocationLine] {
            line.isEnabled = false
            line.isHidden = true
            menu.addItem(line)
        }
        #endif
        menu.addItem(detail)
        menu.addItem(.separator())
        func action(_ id: String, _ zh: String, _ en: String) {
            let item = menu.addItem(withTitle: chinese ? zh : en, action: #selector(performAction(_:)), keyEquivalent: "")
            item.representedObject = id
            item.target = self
            actions[id] = item
        }
        if isRunner {
            action("start", "开始或恢复共享", "Start or resume sharing")
            action("retry-resume", "立即重试", "Retry now")
            action("cancel-resume", "取消本次恢复", "Cancel this resume")
            action("pause-short", "暂停 15 分钟", "Pause for 15 minutes")
            action("pause-hour", "暂停 1 小时", "Pause for one hour")
            action("pause-tomorrow", "暂停到明早 9 点", "Pause until 9 AM tomorrow")
            action("pause", "暂停到手动恢复", "Pause until I resume")
            menu.addItem(.separator())
            for key in ["start", "retry-resume", "cancel-resume", "pause-short", "pause-hour", "pause-tomorrow", "pause"] {
                actions[key]?.isHidden = true
            }
            action("activity", "概览…", "Overview…")
            action("connections", "团队连接…", "Team Connections…")
            action("resources", "资源与时段…", "Resources & Schedule…")
        } else {
            action("activity", "概览…", "Overview…")
            action("jobs", "任务…", "Jobs…")
            action("github", "GitHub 连接…", "GitHub Connections…")
            action("settings", "仓库…", "Repositories…")
            action("pools", "Runner 池…", "Runner Pools…")
            action("devices", "设备与邀请…", "Devices & Invitations…")
        }
        menu.addItem(.separator())
        action("general", "通用设置…", "General…")
        action("updates", "软件更新…", "Software Updates…")
        action("help", "上手指南", "Quick start guide")
        action("open", "打开" + name, "Open " + name)
        menu.addItem(.separator())
        action("quit", "退出" + name, "Quit " + name)
        let button = statusItem?.button
        button?.toolTip = name
        if let url = Bundle.main.url(forResource: "MenuIcon", withExtension: "svg"),
           let image = NSImage(contentsOf: url) {
            image.size = NSSize(width: 19, height: 19)
            image.isTemplate = true
            image.accessibilityDescription = name
            button?.image = image
            button?.title = ""
        } else {
            button?.image = nil
            button?.title = isRunner ? "SM R" : "SM C"
        }
    }

    private func configureMainMenu() {
        let bar = NSMenu()
        func submenu(_ title: String) -> NSMenu {
            let item = NSMenuItem(title: title, action: nil, keyEquivalent: "")
            let menu = NSMenu(title: title)
            item.submenu = menu
            bar.addItem(item)
            return menu
        }
        let app = submenu(appName)
        app.addItem(withTitle: chinese ? "隐藏" + appName : "Hide " + appName, action: #selector(NSApplication.hide(_:)), keyEquivalent: "h")
        let preferences = app.addItem(withTitle: chinese ? "设置…" : "Settings…", action: #selector(showSettings), keyEquivalent: ",")
        preferences.target = self
        app.addItem(.separator())
        app.addItem(withTitle: chinese ? "退出" + appName : "Quit " + appName, action: #selector(NSApplication.terminate(_:)), keyEquivalent: "q")
        let file = submenu(chinese ? "文件" : "File")
        let open = file.addItem(withTitle: chinese ? "显示主窗口" : "Show Main Window", action: #selector(showMain), keyEquivalent: "0")
        open.target = self
        file.addItem(withTitle: chinese ? "关闭窗口" : "Close Window", action: #selector(NSWindow.performClose(_:)), keyEquivalent: "w")
        let edit = submenu(chinese ? "编辑" : "Edit")
        edit.addItem(withTitle: chinese ? "撤销" : "Undo", action: Selector(("undo:")), keyEquivalent: "z")
        edit.addItem(withTitle: chinese ? "重做" : "Redo", action: Selector(("redo:")), keyEquivalent: "Z")
        edit.addItem(.separator())
        for (key, en, zh, selector) in [("x", "Cut", "剪切", "cut:"), ("c", "Copy", "复制", "copy:"),
                                        ("v", "Paste", "粘贴", "paste:"), ("a", "Select All", "全选", "selectAll:")] {
            edit.addItem(withTitle: chinese ? zh : en, action: Selector(selector), keyEquivalent: key)
        }
        let help = submenu(chinese ? "帮助" : "Help")
        let guide = help.addItem(withTitle: chinese ? "余力上手指南" : "SpareMill Quick Start", action: #selector(showGuide), keyEquivalent: "?")
        guide.target = self
        NSApp.mainMenu = bar
    }

    func applicationShouldHandleReopen(_ sender: NSApplication, hasVisibleWindows flag: Bool) -> Bool {
        showPanel()
        return false
    }

    func menuWillOpen(_ menu: NSMenu) {
        #if SPAREMILL_RUNNER
        menuOpen = true
        updateActivity()
        #endif
        send("status")
    }

    #if SPAREMILL_RUNNER
    func menuDidClose(_ menu: NSMenu) {
        menuOpen = false
        elapsedTimer?.invalidate()
        elapsedTimer = nil
    }

    private func updateActivity() {
        let running = localActivity?.running ?? 0
        if let button = statusItem?.button, button.image != nil {
            button.imagePosition = running > 0 ? .imageLeading : .imageOnly
            button.title = running > 0 ? String(running) : ""
        } else {
            statusItem?.button?.title = running > 0 ? "SM R \(running)" : "SM R"
        }
        activityLine.isHidden = localActivity == nil
        let pool = localActivity?.warmSummary(chinese: chinese)
        warmLine.isHidden = pool == nil
        if let pool { warmLine.title = (chinese ? "预热池  " : "Warm Pool  ") + pool }
        allocationLine.isHidden = localActivity?.allocation == nil
        if let allocation = localActivity?.allocation {
            allocationLine.title = (chinese ? "已分配给虚拟机  " : "Allocated to VM  ") + allocation
        }
        refreshElapsed()
        guard menuOpen && running > 0 else {
            elapsedTimer?.invalidate()
            elapsedTimer = nil
            return
        }
        // Update the open menu while AppKit tracks events, without polling the service.
        if elapsedTimer == nil {
            let tick = Timer(timeInterval: 1, repeats: true) { [weak self] _ in MainActor.assumeIsolated { self?.refreshElapsed() } }
            RunLoop.main.add(tick, forMode: .common)
            elapsedTimer = tick
        }
    }

    private func refreshElapsed() {
        guard let local = localActivity else { return }
        var line = local.summary(chinese: chinese)
        if local.started != nil {
            line += (chinese ? "  ·  已运行 " : "  ·  Elapsed ") + local.duration(at: Date())
        }
        activityLine.title = line
    }
    #endif

    func applicationShouldTerminate(_ sender: NSApplication) -> NSApplication.TerminateReply {
        if bridgeEnded || bridgeInput == nil { return .terminateNow }
        if confirmingQuit { return .terminateCancel }
        if model.preparingRestart { return .terminateCancel }
        let unsaved = model.hasUnsavedEdits
        if !quitting && (activeWork > 0 || unsaved || model.performingAction) {
            confirmingQuit = true
            let alert = NSAlert()
            alert.alertStyle = .warning
            alert.messageText = model.t("Quit ", "退出") + appName + model.t("?", "？")
            var lines: [String] = []
            if activeWork > 0 {
                lines.append(role == "runner"
                    ? model.t("Quitting can interrupt work on this Mac. To finish current jobs, pause sharing and close the window instead.",
                              "退出可能中断本机任务。若要让当前任务跑完，请先暂停共享，再关闭窗口。")
                    : model.t("Paired devices still have active work. Quitting may interrupt their jobs or cleanup. Close the window to keep the service running.",
                              "已配对的设备仍有任务，退出可能中断运行或回收。关闭窗口即可保持后台服务运行。"))
            }
            if unsaved { lines.append(model.t("Unsaved changes will be lost.", "未保存的修改会丢失。")) }
            if model.performingAction { lines.append(model.t("An action is still in progress.", "还有操作正在进行。")) }
            alert.informativeText = lines.joined(separator: "\n")
            alert.addButton(withTitle: model.t("Keep Running", "继续运行"))
            alert.addButton(withTitle: model.t("Quit Anyway", "仍要退出")).hasDestructiveAction = true
            let response = alert.runModal()
            confirmingQuit = false
            if response != .alertSecondButtonReturn { return .terminateCancel }
        }
        if !quitting {
            quitting = true
            stopReminder()
            send("quit")
        }
        return .terminateLater
    }

    func applicationWillTerminate(_ notification: Notification) { timer?.invalidate() }

    @objc private func performAction(_ item: NSMenuItem) {
        guard let action = item.representedObject as? String else { return }
        switch action {
        case "quit": NSApp.terminate(nil)
        case "open": showPanel()
        case "connections": showPanel(.connection)
        case "devices": showPanel(.devices)
        case "general": showSettings()
        case "help": showGuide()
        case "resources": showPanel(.resources)
        case "github": showPanel(.github)
        case "pools": showPanel(.pools)
        case "settings": showPanel(.repository)
        case "activity": showPanel(.overview)
        case "jobs": showPanel(.jobs)
        case "updates": showPanel(.updates)
        case "start", "retry-resume":
            if panel?.window.attachedSheet != nil { panel?.bringForward(); return }
            if model.hasUnsavedEdits { showPanel() }
            model.perform(action)
        case "cancel-resume": model.perform(action)
        case "pause": model.perform("pause")
        case "pause-short": model.perform("pause", ["for": "15m"])
        case "pause-hour": model.perform("pause", ["for": "1h"])
        case "pause-tomorrow": model.perform("pause", ["until": "tomorrow"])
        default: break
        }
    }

    @objc private func showMain() { showPanel() }
    @objc private func showGuide() { NSWorkspace.shared.open(model.guideURL) }
    @objc private func showSettings() { showPanel(.general) }

    private let writer = DispatchQueue(label: "dev.sparemill.desktop.commands")

    private func sendCommand(_ command: String, _ fields: [String: String]) {
        var fields = fields
        if ["refresh", "status", "update-resume"].contains(command),
           model.hasUnsavedEdits || panel?.window.attachedSheet != nil {
            fields["editing"] = "true"
        }
        guard let data = try? JSONSerialization.data(withJSONObject: ["command": command, "fields": fields]) else { return }
        writeLine(data)
    }

    private func send(_ action: String) { sendCommand(action, [:]) }

    private func writeLine(_ data: Data) {
        guard let input = bridgeInput else { return }
        writer.async {
            var line = data
            line.append(10)
            try? input.write(contentsOf: line)
        }
    }
}

@main
struct SpareMillDesktop {
    static func main() {
        signal(SIGPIPE, SIG_IGN)
        let app = NSApplication.shared
        app.setActivationPolicy(.accessory)
        let delegate = SpareMillMenu()
        app.delegate = delegate
        withExtendedLifetime(delegate) { app.run() }
    }
}

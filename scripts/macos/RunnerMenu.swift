import AppKit
import SwiftUI

final class SpareMillMenu: NSObject, NSApplicationDelegate, NSMenuDelegate {
    private let menu = NSMenu()
    private let status = NSMenuItem(title: "SpareMill", action: nil, keyEquivalent: "")
    private let detail = NSMenuItem(title: "", action: nil, keyEquivalent: "")
    private var actions: [String: NSMenuItem] = [:]
    private var statusItem: NSStatusItem?
    private var timer: Timer?
    #if SPAREMILL_RUNNER
    private let role = "runner"
    private let activityLine = NSMenuItem(title: "", action: nil, keyEquivalent: "")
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
        if CommandLine.arguments.contains("--no-browser") { send("status") }
        else { showPanel() }
        let timer = Timer(timeInterval: 6, repeats: true) { [weak self] _ in
            guard let self, !self.quitting else { return }
            if self.panel?.window.isVisible == true { self.model.refresh() }
            else { self.send("status") }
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
                        RunLoop.main.perform(inModes: [.default, .eventTracking, .modalPanel]) { self.apply(state) }
                    }
                    buffer.removeSubrange(...newline)
                }
                if buffer.count > 8 * 1024 * 1024 { break }
            }
            RunLoop.main.perform(inModes: [.default, .eventTracking, .modalPanel]) { self.bridgeDidEnd() }
        }
        return true
    }

    private func bridgeDidEnd() {
        bridgeEnded = true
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
        status.title = disconnected ? model.t("Reconnecting…", "正在重新连接…") : (state["label"] as? String ?? appName)
        if disconnected, quitting, state["command"] as? String == "quit" {
            quitting = false
            NSApp.reply(toApplicationShouldTerminate: false)
        }
        detail.title = state["service_notice"] as? String ?? state["detail"] as? String ?? ""
        detail.isHidden = detail.title.isEmpty
        actions["start"]?.isEnabled = (state["can_start"] as? Bool) == true
        actions["pause"]?.isEnabled = (state["can_pause"] as? Bool) == true
        actions["pause-hour"]?.isEnabled = (state["can_set_timer"] as? Bool) == true
        actions["pause-tomorrow"]?.isEnabled = (state["can_set_timer"] as? Bool) == true
        model.receive(state)
        #if SPAREMILL_RUNNER
        localActivity = disconnected ? nil : LocalRunnerActivity(state["local_activity"])
        // Lightweight menu responses do not carry a full overview snapshot.
        if state["status"] == nil, !model.status.isEmpty {
            model.status["local_activity"] = disconnected ? nil : state["local_activity"]
        }
        updateActivity()
        #endif
    }

    private func showPanel(_ section: NativeSection? = nil) {
        if let section { model.navigate(section) }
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
        for line in [activityLine, allocationLine] {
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
            action("pause-hour", "暂停 1 小时", "Pause for one hour")
            action("pause-tomorrow", "暂停到明早 9 点", "Pause until 9 AM tomorrow")
            action("pause", "暂停到手动恢复", "Pause until I resume")
            menu.addItem(.separator())
            action("activity", "本机运行状态…", "Local activity…")
            action("connections", "团队连接…", "Team connections…")
            action("resources", "资源设置…", "Resource settings…")
        } else {
            action("activity", "运行状态…", "Activity…")
            action("jobs", "任务记录…", "Job history…")
            action("github", "GitHub 连接…", "GitHub Connections…")
            action("settings", "仓库…", "Repositories…")
            action("pools", "Runner 池…", "Runner Pools…")
        }
        action("updates", "软件更新…", "Software updates…")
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
        file.addItem(withTitle: chinese ? "关闭窗口" : "Close Window", action: #selector(NSWindow.performClose(_:)), keyEquivalent: "w")
        let edit = submenu(chinese ? "编辑" : "Edit")
        edit.addItem(withTitle: chinese ? "撤销" : "Undo", action: Selector(("undo:")), keyEquivalent: "z")
        edit.addItem(withTitle: chinese ? "重做" : "Redo", action: Selector(("redo:")), keyEquivalent: "Z")
        edit.addItem(.separator())
        for (key, en, zh, selector) in [("x", "Cut", "剪切", "cut:"), ("c", "Copy", "复制", "copy:"),
                                        ("v", "Paste", "粘贴", "paste:"), ("a", "Select All", "全选", "selectAll:")] {
            edit.addItem(withTitle: chinese ? zh : en, action: Selector(selector), keyEquivalent: key)
        }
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
            let tick = Timer(timeInterval: 1, repeats: true) { [weak self] _ in self?.refreshElapsed() }
            RunLoop.main.add(tick, forMode: .common)
            elapsedTimer = tick
        }
    }

    private func refreshElapsed() {
        guard let local = localActivity else { return }
        var line = (chinese ? "本机运行中的 Runner  " : "Active runners  ") + local.count
        if local.started != nil {
            line += (chinese ? "  ·  已运行 " : "  ·  Elapsed ") + local.duration(at: Date())
        }
        activityLine.title = line
    }
    #endif

    func applicationShouldTerminate(_ sender: NSApplication) -> NSApplication.TerminateReply {
        if bridgeEnded || bridgeInput == nil { return .terminateNow }
        if !quitting {
            quitting = true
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
        case "resources": showPanel(.resources)
        case "github": showPanel(.github)
        case "pools": showPanel(.pools)
        case "settings": showPanel(.repository)
        case "activity": showPanel(.overview)
        case "jobs": showPanel(.jobs)
        case "updates": showPanel(.updates)
        case "start": model.perform("start")
        case "pause": model.perform("pause")
        case "pause-hour": model.perform("pause", ["for": "1h"])
        case "pause-tomorrow": model.perform("pause", ["until": "tomorrow"])
        default: break
        }
    }

    @objc private func showSettings() { showPanel(.general) }

    private let writer = DispatchQueue(label: "dev.sparemill.desktop.commands")

    private func sendCommand(_ command: String, _ fields: [String: String]) {
        guard let data = try? JSONSerialization.data(withJSONObject: ["command": command, "fields": fields]) else { return }
        writeLine(data)
    }

    private func send(_ action: String) { writeLine(Data(action.utf8)) }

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

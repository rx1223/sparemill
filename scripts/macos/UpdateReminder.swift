import AppKit
import SwiftUI

@MainActor
final class UpdateReminder {
    private let size = NSSize(width: 384, height: 134)
    private var panel: ReminderPanel?
    private var display: NSNumber?
    private var bottomSlot: FileHandle?

    func show(role: String, chinese: Bool, version: String, busy: Bool, draft: NativeSection?, seconds: Int?, manual: Bool = false,
              onUpdate: @escaping () -> Void, onLater: @escaping () -> Void) {
        let screens = NSScreen.screens
        let number = NSDeviceDescriptionKey("NSScreenNumber")
        let current = screens.first { $0.deviceDescription[number] as? NSNumber == display }
        guard let screen = current ?? screens.first(where: { $0.frame.contains(NSEvent.mouseLocation) })
                ?? NSScreen.main ?? screens.first else { return }
        if panel == nil || current == nil {
            display = screen.deviceDescription[number] as? NSNumber
            bottomSlot = reserveBottomSlot(display?.uint32Value ?? 0)
        }

        let card = ReminderCard(role: role, chinese: chinese, version: version, busy: busy,
                                draft: draft, seconds: seconds, manual: manual, onUpdate: onUpdate, onLater: onLater)
        let window = panel ?? ReminderPanel(card: card, size: size)
        if panel != nil { window.host.rootView = card }
        panel = window

        let frame = screen.visibleFrame
        let offset = bottomSlot == nil ? size.height + 12 : 0
        let origin = NSPoint(x: frame.maxX - size.width - 16, y: frame.minY + 16 + offset)
        if window.frame.origin != origin { window.setFrameOrigin(origin) }
        if !window.isVisible { window.orderFrontRegardless() }
    }

    func hide() {
        panel?.orderOut(nil)
        panel = nil
        bottomSlot = nil
        display = nil
    }

    // Runner and Coordinator run in separate processes. The first reminder takes
    // the bottom spot until hidden or its process exits. The second sits above it.
    private func reserveBottomSlot(_ display: UInt32) -> FileHandle? {
        let file = FileManager.default.temporaryDirectory
            .appendingPathComponent("sparemill-reminder-\(display).lock")
        let fd = open(file.path, O_CREAT | O_RDWR | O_CLOEXEC | O_NOFOLLOW, 0o600)
        guard fd >= 0 else { return nil }
        let handle = FileHandle(fileDescriptor: fd, closeOnDealloc: true)
        return flock(fd, LOCK_EX | LOCK_NB) == 0 ? handle : nil
    }
}

private final class ReminderHost: NSHostingView<ReminderCard> {
    override func acceptsFirstMouse(for event: NSEvent?) -> Bool { true }
}

private final class ReminderPanel: NSPanel {
    let host: ReminderHost
    override var canBecomeKey: Bool { false }
    override var canBecomeMain: Bool { false }

    init(card: ReminderCard, size: NSSize) {
        host = ReminderHost(rootView: card)
        super.init(contentRect: NSRect(origin: .zero, size: size),
                   styleMask: [.borderless, .nonactivatingPanel], backing: .buffered, defer: false)
        isReleasedWhenClosed = false
        isRestorable = false
        hidesOnDeactivate = false
        isExcludedFromWindowsMenu = true
        collectionBehavior = [.canJoinAllSpaces, .fullScreenAuxiliary, .ignoresCycle, .stationary]
        level = .floating
        isOpaque = false
        backgroundColor = .clear
        hasShadow = true
        host.sizingOptions = []
        contentView = host
    }
}

private struct ReminderCard: View {
    let role: String
    let chinese: Bool
    let version: String
    let busy: Bool
    let draft: NativeSection?
    let seconds: Int?
    let manual: Bool
    let onUpdate: () -> Void
    let onLater: () -> Void

    private var name: String {
        role == "runner" ? (chinese ? "余力共享端" : "SpareMill Runner")
                         : (chinese ? "余力管理端" : "SpareMill Coordinator")
    }

    private var message: String {
        if manual {
            return chinese ? "发现新版本，请查看更新并确认安装。"
                           : "A new version is available. Review and confirm the update to install it."
        }
        if let draft {
            let name = draft.title(chinese)
            return chinese ? "请先处理「\(name)」中未完成的编辑，之后再自动重启。"
                           : "Finish editing in \(name) before restarting."
        }
        if busy {
            return chinese ? "空闲后将自动更新，当前任务不会中断。"
                           : "SpareMill will update when idle. Running jobs won’t be interrupted."
        }
        guard let seconds else {
            return chinese ? "应用空闲后将自动重启并更新。"
                           : "SpareMill will restart to update when idle."
        }
        if chinese { return "将在 \(seconds) 秒后自动重启并更新。" }
        return "Restarting to update in \(seconds) \(seconds == 1 ? "second" : "seconds")."
    }

    private var action: String {
        if manual { return chinese ? "查看更新" : "View Update" }
        if draft != nil { return chinese ? "查看编辑" : "Review Changes" }
        if busy || seconds == nil { return chinese ? "空闲时更新" : "Update When Idle" }
        return chinese ? "立即更新" : "Update Now"
    }

    var body: some View {
        let shape = RoundedRectangle(cornerRadius: 18, style: .continuous)
        HStack(alignment: .top, spacing: 12) {
            Image(nsImage: NSApp.applicationIconImage)
                .resizable().interpolation(.high).scaledToFit()
                .frame(width: 46, height: 46).accessibilityHidden(true)
            VStack(alignment: .leading, spacing: 5) {
                HStack(spacing: 8) {
                    Text(name).font(.headline).layoutPriority(1)
                    Text(version.hasPrefix("v") ? version : "v" + version)
                        .font(.caption.weight(.semibold)).monospacedDigit()
                        .padding(.horizontal, 7).padding(.vertical, 2)
                        .background(.quaternary, in: Capsule())
                }.lineLimit(1)
                Text(message).foregroundStyle(.secondary).monospacedDigit()
                    .fixedSize(horizontal: false, vertical: true)
                Spacer(minLength: 4)
                HStack(spacing: 10) {
                    Spacer()
                    Button(chinese ? "稍后" : "Later", action: onLater)
                        .buttonStyle(.bordered)
                    Button(action, action: onUpdate)
                        .buttonStyle(.borderedProminent)
                }
            }
        }
        .padding(16)
        .background(.regularMaterial, in: shape)
        .overlay(shape.strokeBorder(.primary.opacity(0.10)))
        .environment(\.controlActiveState, .key)
    }
}

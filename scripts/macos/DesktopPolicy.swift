import AppKit

enum DesktopLaunch {
    // An updater relaunch passes --data-dir even for the default profile.
    // The macOS login item always launches with the default profile.
    static func isCustomProfile(_ arguments: [String], role: String) -> Bool {
        guard let i = arguments.firstIndex(of: "--data-dir"), arguments.indices.contains(i + 1),
              !arguments[i + 1].isEmpty else { return false }
        guard let support = FileManager.default.urls(for: .applicationSupportDirectory, in: .userDomainMask).first
        else { return true }
        let standard = support.appendingPathComponent("Local CI").appendingPathComponent(role)
        let requested = URL(fileURLWithPath: arguments[i + 1])
        return requested.standardizedFileURL.resolvingSymlinksInPath().path !=
            standard.standardizedFileURL.resolvingSymlinksInPath().path
    }

    // Only the login item event can request sharing. Restoring windows,
    // launching by hand and an updater handoff all have separate semantics.
    static func isLogin(_ event: NSAppleEventDescriptor?, enabled: Bool, arguments: [String]) -> Bool {
        enabled && !arguments.contains("--data-dir") && !arguments.contains("--resume-update")
            && event?.eventID == kAEOpenApplication
            && event?.paramDescriptor(forKeyword: AEKeyword(keyAEPropData))?.enumCodeValue == keyAELaunchedAsLogInItem
    }
}

struct UpdateNotice {
    private(set) var target: String?
    private(set) var manual = false
    private var deadline: TimeInterval?
    private var approved = false
    private var dismissedManual: String?

    mutating func receive(_ version: String?, manual: Bool, ready: Bool, now: TimeInterval) {
        if target != version || self.manual != manual {
            approved = false
            deadline = nil
        }
        self.manual = manual
        target = manual && version == dismissedManual ? nil : version
        if !ready || manual || target == nil {
            deadline = nil
        } else if deadline == nil {
            deadline = now + 20
        }
    }

    mutating func dismiss() {
        if manual { dismissedManual = target }
        receive(nil, manual: false, ready: false, now: 0)
    }

    mutating func approve() { approved = true }

    enum Action: Equatable {
        case hidden, remind(Int?), confirm
    }

    mutating func action(now: TimeInterval, blocked: Bool) -> Action {
        guard target != nil else { return .hidden }
        if blocked { deadline = nil }
        guard let deadline else { return approved ? .hidden : .remind(nil) }
        if approved || now >= deadline { return .confirm }
        return .remind(Int(ceil(deadline - now)))
    }
}

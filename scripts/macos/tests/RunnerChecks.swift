@main
enum RunnerModelChecks {
    static func main() {
        let login = NSAppleEventDescriptor(eventClass: AEEventClass(kCoreEventClass), eventID: AEEventID(kAEOpenApplication),
                                           targetDescriptor: nil, returnID: AEReturnID(kAutoGenerateReturnID),
                                           transactionID: AETransactionID(kAnyTransactionID))
        precondition(!DesktopLaunch.isLogin(nil, enabled: true, arguments: []))
        precondition(!DesktopLaunch.isLogin(login, enabled: true, arguments: []))
        login.setParam(NSAppleEventDescriptor(enumCode: OSType(keyAELaunchedAsLogInItem)), forKeyword: AEKeyword(keyAEPropData))
        precondition(DesktopLaunch.isLogin(login, enabled: true, arguments: []))
        precondition(!DesktopLaunch.isLogin(login, enabled: false, arguments: []))
        for flag in ["--data-dir", "--resume-update"] {
            precondition(!DesktopLaunch.isLogin(login, enabled: true, arguments: [flag, "test"]))
        }

        let support = FileManager.default.urls(for: .applicationSupportDirectory, in: .userDomainMask).first!
        for role in ["runner", "coordinator"] {
            let standard = support.appendingPathComponent("Local CI").appendingPathComponent(role)
            precondition(!DesktopLaunch.isCustomProfile([], role: role))
            precondition(!DesktopLaunch.isCustomProfile(["--data-dir", standard.path + "/", "--resume-update", "test"], role: role))
            precondition(DesktopLaunch.isCustomProfile(["--data-dir", standard.path + "-other"], role: role))
        }

        var notice = UpdateNotice()
        notice.receive("2.0.0", manual: false, ready: false, now: 0)
        precondition(notice.action(now: 60, blocked: false) == .remind(nil))
        notice.receive("2.0.0", manual: false, ready: true, now: 60)
        notice.receive("2.0.0", manual: false, ready: true, now: 66)
        precondition(notice.action(now: 79, blocked: false) == .remind(1))
        precondition(notice.action(now: 80, blocked: true) == .remind(nil))
        notice.receive("2.0.0", manual: false, ready: true, now: 90)
        precondition(notice.action(now: 110, blocked: false) == .confirm)
        notice.dismiss()
        precondition(notice.action(now: 120, blocked: false) == .hidden)
        notice.receive("2.0.0", manual: true, ready: false, now: 130)
        notice.dismiss()
        notice.receive("2.0.0", manual: true, ready: false, now: 140)
        precondition(notice.action(now: 160, blocked: false) == .hidden)
        notice.receive("2.0.0", manual: false, ready: false, now: 170)
        notice.approve()
        precondition(notice.action(now: 171, blocked: false) == .hidden)
        notice.receive("2.0.0", manual: false, ready: true, now: 175)
        precondition(notice.action(now: 175, blocked: false) == .confirm)
        print("Login events, update grace period, postponement and busy approvals passed.")

        let checks: [(String, String, RunnerInvitation.Issue?)] = [
            ("", "", .empty), ("  https://example.test:8787\n  test-code  ", "", nil),
            ("http://localhost:8787 code", "", nil), ("http://127.0.0.1:8787 code", "", nil),
            ("http://[::1]:8787 code", "", nil), ("code", "https://example.test", nil),
            ("code", "", .needsAddress), ("https://example.test", "", .missingCode),
            ("http://example.test code", "", .invalidAddress),
            ("https://u:p@example.test code", "", .invalidAddress),
            ("https://example.test?q=1 code", "", .invalidAddress),
            ("https://example.test/foo code", "", .invalidAddress),
            ("https://example.test:80000 code", "", .invalidAddress),
            ("https://example.test code extra", "", .invalid),
            ("https://example.test code", "http://other.test", nil),
        ]
        for (raw, url, expected) in checks {
            let value = RunnerInvitation(raw, fallback: url)
            precondition(value.issue == expected, raw)
        }
        precondition(RunnerInvitation("https://example.test code", fallback: "").matches("https://EXAMPLE.TEST/"))
        precondition(!RunnerInvitation("https://example.test code", fallback: "").matches("https://other.test"))
        print("Invitation parsing: \(checks.count) inputs and replacement checks passed.")
        let values = [0, 1, 255, 512, 1024, 1025, 16385, 32768, 65536, 123456, 1_048_576]
        for value in values {
            let text = RunnerResourceEdits.memoryInput(value)
            precondition(RunnerResourceEdits.parseMemory(text, max: value) == value, text)
        }
        for value in ["1.3", "-1", "15", "", "e"] {
            precondition(RunnerResourceEdits.parseCPU(value, max: 12) == nil)
        }
        for value in ["", "-1", "..", ".", "inf", "NaN", "1e-10", "128", "1,2"] {
            precondition(RunnerResourceEdits.parseMemory(value, max: 32768) == nil)
        }
        precondition(RunnerResourceEdits.parseMemory("4.5", max: 32768) == 4608)
        print("Resource validation: invalid values and MiB round trips passed.")
        let edits = RunnerResourceEdits()
        var saved = RunnerPolicy([
            "reserve_cpu": 4, "reserve_memory_mib": 32768, "max_runners": 4, "schedule": "weekdays@22:30-07:00",
        ])
        edits.update(saved)
        precondition(
            edits.cpuText == "4" && edits.memoryText == "32" && edits.draft.hours.schedule == "weekdays@22:30-07:00"
        )
        edits.cpuText = "5"
        edits.draft.cpu = 5
        saved.slots = 2
        edits.update(saved)
        precondition(edits.draft.slots == 2 && edits.draft.cpu == 5 && !edits.conflict)
        saved.cpu = 3
        edits.update(saved)
        precondition(edits.draft.cpu == 5 && edits.conflict)
        edits.revert(saved)
        precondition(edits.draft.cpu == 3 && !edits.conflict)
        precondition(!edits.hasChanges)
        edits.cpuText = ""
        precondition(edits.hasChanges)
        edits.revert(saved)
        var commands: [String] = []
        let model = NativePanelModel(role: "runner", send: { op, _ in commands.append(op) })
        let state: [String: Any] = ["reserve_cpu": 4, "reserve_memory_mib": 8192, "max_runners": 2]
        model.runnerEdits.sync(state)
        model.navigate(.resources)
        model.runnerEdits.cpuText = "5"
        model.runnerEdits.draft.cpu = 5
        model.navigate(.connection)
        model.runnerEdits.sync(state)
        model.navigate(.resources)
        precondition(model.runnerEdits.hasChanges && model.runnerEdits.cpuText == "5")
        model.confirmRestartIfIdle(hidden: true)
        precondition(commands.isEmpty && !model.preparingRestart)
        var accepted = state
        accepted["reserve_cpu"] = 5
        model.runnerEdits.sync(accepted)
        precondition(!model.runnerEdits.hasChanges && model.runnerEdits.cpuText == "5")
        model.confirmRestartIfIdle(hidden: true)
        precondition(commands == ["update-confirm"] && model.preparingRestart)
        model.confirmRestartIfIdle(hidden: true)
        precondition(commands.count == 1)
        model.receive(["command": "update-confirm", "update_ready": false])
        precondition(!model.busy)
        print("Draft, conflict, pane switch, save and reset passed.")
        let status = LocalRunnerActivity(
            [
                "stage": "running", "running_count": 2, "max_runners": 4, "elapsed_seconds": 3599,
                "allocated_cpu": 4, "allocated_memory_mib": 6144,
            ], now: Date(timeIntervalSince1970: 3600))!
        precondition(
            status.count == "2 / 4" && status.allocation == "4 vCPU · 6 GiB"
                && status.duration(at: Date(timeIntervalSince1970: 3601)) == "01:00:00")
        precondition(status.warmSummary(chinese: true) == nil)
        let warm = LocalRunnerActivity(["stage": "idle", "running_count": 0, "max_runners": 2,
                                        "warm_vms": 2, "warm_ready": 1, "allocated_cpu": 4, "allocated_memory_mib": 6144])!
        precondition(warm.count == "0 / 2" && warm.started == nil && warm.allocation == "4 vCPU · 6 GiB")
        precondition(warm.warmSummary(chinese: false) == "1 ready · 1 preparing")
        precondition(warm.warmSummary(chinese: true) == "1 台就绪 · 1 台准备中")
        let pool = RunnerResourceEdits()
        let initial = RunnerPolicy(["max_runners": 3])
        pool.update(initial)
        precondition(pool.draft.warmPool == 0 && !pool.hasChanges)
        pool.draft.warmPool = 3
        pool.draft.setSlots(2)
        precondition(pool.draft.warmPool == 2 && pool.hasChanges)
        pool.revert(initial)
        pool.draft.warmPool = 3
        pool.update(RunnerPolicy(["max_runners": 1]))
        precondition(pool.conflict && pool.draft.warmPool == 3 && pool.draft.slots == 3)
        pool.revert(initial)
        pool.draft.setSlots(1)
        pool.update(RunnerPolicy(["max_runners": 3, "warm_pool": 2]))
        precondition(pool.conflict && pool.draft.slots == 1 && pool.draft.warmPool == 0)
        print("Concurrent VM summary and Warm Pool settings passed.")
        let smart = RunnerResourceEdits()
        smart.sync(state)
        precondition(!smart.draft.smart && !smart.hasChanges)
        smart.draft.smart = true
        smart.sync(state.merging(["sharing_reason": "New sample"]) { _, next in next })
        precondition(smart.draft.smart && smart.hasChanges)
        var savedSmart = state
        savedSmart["smart_sharing"] = true
        smart.sync(savedSmart)
        precondition(smart.draft.smart && !smart.hasChanges)
        smart.draft.cpu = 3
        smart.cpuText = "3"
        smart.sync(state)
        precondition(!smart.draft.smart && smart.draft.cpu == 3 && smart.hasChanges)
        print("Smart Sharing draft, save and concurrent edits passed.")
    }
}

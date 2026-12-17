@main
enum RunnerModelChecks {
    static func main() {
        precondition(!RunnerHealth([:]).needsAttention)
        let retry = RunnerHealth(["health": ["cleanup": "scheduled", "retry_number": 1,
                                           "retry_limit": 3, "retry_at": "2026-12-17T12:34:56.123456Z"]])
        precondition(retry.needsAttention && retry.retryAt != nil && !retry.connectionIssue)
        let manual = RunnerHealth(["health": ["cleanup": "manual", "retry_number": 1, "retry_limit": 3,
                                            "retry_at": "2026-12-17T12:34:56Z", "denied": 1, "unreachable": 2]])
        precondition(manual.retryAt == nil && manual.connectionIssue && manual.denied == 1 && manual.unreachable == 2)
        precondition(RunnerHealth(["health": ["disk_blocked": true]]).needsAttention)
        print("Runner health, automatic cleanup and manual repair checks passed.")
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
        checkSharing()
        checkPairing()
        checkDrafts()
    }

    private static func checkSharing() {
        var status: [String: Any] = ["state": "paused", "resume_pending": true, "can_start": true, "can_pause": true]
        let pending = RunnerSharingActions(status, hasEnabledTeam: true)
        precondition(pending.resuming && !pending.sharingEnabled && !pending.canPair && !pending.timedPauses)
        status["resume_pending"] = false
        status["resume_at"] = "2026-12-17T07:12:00Z"
        let paused = RunnerSharingActions(status, hasEnabledTeam: true)
        precondition(!paused.resuming && !paused.sharingEnabled && !paused.canPair)
        status = ["state": "accepting", "can_set_timer": true, "can_pause": true]
        let allPaused = RunnerSharingActions(status, hasEnabledTeam: false)
        precondition(allPaused.sharingEnabled && !allPaused.timedPauses && !allPaused.canPair)
        precondition(RunnerSharingActions(status, hasEnabledTeam: true).timedPauses)
        status["can_set_timer"] = false
        precondition(RunnerSharingActions(status, hasEnabledTeam: false).sharingEnabled)
        let activity = LocalRunnerActivity(["running_count": 0, "max_runners": 4, "allocated_cpu": 2, "allocated_memory_mib": 3584])!
        precondition(activity.summary(chinese: false) == "0 running · 4 maximum")
        precondition(activity.summary(chinese: true) == "运行中 0 台 · 上限 4 台")
        precondition(activity.allocation?.hasSuffix(" GiB") == true)
        precondition(RunnerSize.limit(totalCPU: 8, totalMemory: 16384, reservedCPU: 2, reservedMemory: 4096) == "6 vCPU · 12 GiB")
        print("Resume, pause, VM count and sharing limit checks passed.")
    }

    private static func checkPairing() {
        let primary = NativeConnection(["id": "a", "coordinator_url": "https://a.test", "selected": true, "busy": true])!
        let secondary = NativeConnection(["id": "b", "coordinator_url": "https://b.test", "paused": true])!
        let target = RunnerRepairTarget(secondary)
        let fields = target.fields(in: [primary, secondary], macPaused: false, sharing: true)
        precondition(fields == ["connection_id": "b", "repair_primary": "false"])
        for field in ["busy", "draining", "selected", "paused"] {
            var changed = secondary.record
            changed[field] = field != "paused"
            let updated = NativeConnection(changed)!
            precondition(target.fields(in: [updated, primary], macPaused: false, sharing: true) == nil)
            if field == "paused" {
                precondition(target.fields(in: [updated], macPaused: true, sharing: false) == fields)
            }
        }
        precondition(target.resolve(in: [primary]) == nil)
        precondition(target.resolve(in: [NativeConnection(["id": "b", "coordinator_url": "https://c.test"])!]) == nil)
        var calls: [String] = []
        let model = NativePanelModel(role: "runner", send: { op, _ in calls.append(op) })
        model.receive(["command": "refresh", "status": ["paired": false, "state": "paused"]])
        precondition(model.section == .connection)
        model.pairDeviceName = "Desk"
        model.pairAddress = "https://example.test"
        model.pairingHasSecret = true
        model.confirmRestartIfIdle(hidden: false)
        model.navigate(.general)
        precondition(model.showDiscard && model.section == .connection && calls.isEmpty)
        model.discardAndNavigate()
        precondition(!model.pairingHasSecret && model.section == .general)
        model.navigate(.connection)
        precondition(model.pairAddress == "https://example.test" && model.pairDeviceName == "Desk")
        model.perform("pair")
        precondition(model.performingAction)
        model.receive(["command": "pair", "disconnected": true])
        precondition(model.busy && !model.performingAction && !model.errorMessage.isEmpty)
        model.perform("pair")
        model.refresh(manual: true)
        precondition(calls == ["pair", "refresh"])
        print("Targeted repair, first invitation, draft navigation and disconnected pairing checks passed.")
    }

    private static func checkDrafts() {
        let status: [String: Any] = [
            "paired": true, "state": "paused", "capacity_known": true,
            "total_cpu": 8, "total_memory_mib": 32768,
            "reserve_cpu": 2, "reserve_memory_mib": 8192, "reserve_revision": "r1",
        ]
        for start in ["start", "pair", "retry-resume"] {
            var calls: [(String, [String: String])] = []
            let model = NativePanelModel(role: "runner", send: { calls.append(($0, $1)) })
            var initial = status
            if start == "pair" { initial["paired"] = false }
            model.receive(["command": "refresh", "status": initial])
            model.runnerEdits.cpuText = "6"
            model.runnerEdits.draft.cpu = 6
            let fields = start == "pair" ? ["share": "start", "code": "example", "url": "https://example.test"] : [:]
            model.perform(start, fields)
            precondition(calls.isEmpty && model.showStartChoice && model.canSaveAndStart)
            model.resolveStart(save: nil)
            precondition(!model.showStartChoice && calls.isEmpty && model.runnerEdits.hasChanges)
            model.perform(start, fields)
            model.resolveStart(save: true)
            precondition(calls.count == 1 && calls[0].0 == "reserve")
            precondition(calls[0].1 == ["cpu": "6", "memory_mib": "8192", "revision": "r1"])
            model.receive(["command": "reserve", "error": "failed", "status": initial])
            precondition(calls.count == 1 && model.runnerEdits.hasChanges && !model.busy)
            model.perform(start, fields)
            model.resolveStart(save: true)
            model.receive(["command": "reserve", "status": initial])
            precondition(calls.count == 2 && model.runnerEdits.hasChanges && !model.errorMessage.isEmpty)
            model.perform(start, fields)
            model.resolveStart(save: true)
            var saved = initial
            saved["reserve_cpu"] = 6
            model.receive(["command": "reserve", "status": saved])
            precondition(calls.map { $0.0 } == ["reserve", "reserve", "reserve", start])
            precondition(calls[3].1 == fields && !model.runnerEdits.hasChanges)
        }
        var calls: [String] = []
        let model = NativePanelModel(role: "runner", send: { op, _ in calls.append(op) })
        model.receive(["command": "refresh", "status": status])
        model.runnerEdits.cpuText = ""
        model.perform("start")
        precondition(!model.canSaveAndStart && model.showStartChoice)
        model.resolveStart(save: false)
        precondition(calls == ["start"] && model.runnerEdits.hasChanges)
        let edits = RunnerResourceEdits()
        edits.sync(status)
        edits.cpuText = "6"
        edits.draft.cpu = 6
        var external = status
        external["reserve_cpu"] = 4
        external["reserve_revision"] = "r2"
        edits.sync(external)
        precondition(edits.conflict && edits.reserveFields(external) == nil)
        precondition(edits.reserveFields(external, allowConflict: true)?["revision"] == "r2")
        precondition(edits.reserveFields(status, allowConflict: true) == nil)
        print("Saved, unsaved, invalid, failed and conflicting limits before starting checks passed.")
    }
}

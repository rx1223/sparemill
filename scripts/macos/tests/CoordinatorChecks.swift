@main struct CoordinatorModelChecks {
    @MainActor static func main() {
        var sent: [(String, [String: String])] = []
        let m = NativePanelModel(role: "coordinator") { op, form in sent.append((op, form)) }
        let status: Record = [
            "configured": true, "connection_id": "org/repo", "repository": "org/repo",
            "connections": [["id": "org/repo", "repository": "org/repo", "selected": true, "active_leases": 2]],
        ]
        m.receive(["command": "refresh", "status": status])
        precondition(m.connections.first?.busy == true)
        m.navigate(.repository)
        m.repositoryEdited = true
        m.confirmRestartIfIdle(hidden: false)
        precondition(!m.preparingRestart && sent.isEmpty)
        m.navigate(.devices)
        precondition(m.section == .repository && m.showDiscard)
        m.discardAndNavigate()
        precondition(m.section == .devices && !m.repositoryEdited)
        m.showDiscard = false
        m.confirmRestartIfIdle(hidden: false)
        precondition(m.preparingRestart && sent.last?.0 == "update-confirm")
        m.receive(["command": "update-confirm", "update_ready": false])
        precondition(!m.busy)
        let legacy: Record = ["cpus": 2, "memory_mib": 3072]
        precondition(guestSize(legacy, prefix: "Needs ") == "Needs 2 vCPU · 3 GiB")
        precondition(guestSize([:], prefix: "Needs ") == "—")
        var scheduling = RepositoryScheduling(legacy)
        precondition(!scheduling.enabled && scheduling.minimumCPUs == 0)
        scheduling.enabled = true
        precondition(scheduling.minimumSize(legacy) == "2 vCPU · 3 GiB")
        scheduling.minimumCPUs = 1
        precondition(scheduling.valid(for: 2) && scheduling.minimumSize(legacy) == "1 vCPU · 3 GiB")
        var draft = ["cpus": "2"]
        scheduling.write(to: &draft)
        m.perform("configure", draft)
        precondition(sent.last?.1["smart_scheduling"] == "true" && sent.last?.1["scheduling_min_cpus"] == "1")
        let active = RepositoryScheduling(["smart_scheduling": true, "scheduling_min_cpus": 1])
        precondition(active.enabled && active.minimumSize(legacy) == "1 vCPU · 3 GiB")
        let saved = RepositoryScheduling(["smart_scheduling": false, "scheduling_min_cpus": 2])
        precondition(!saved.enabled && saved.valid(for: 1) && saved.valid(for: 2))
        var smaller = ["cpus":"1"]
        saved.write(to: &smaller)
        precondition(saved.followsDefaultOnSave(1) && smaller["scheduling_min_cpus"] == "0")
        var larger = ["cpus":"4"]
        saved.write(to: &larger)
        precondition(!saved.followsDefaultOnSave(4) && larger["scheduling_min_cpus"] == "2")
        var enabled = saved
        enabled.enabled = true
        precondition(!enabled.followsDefaultOnSave(1) && !enabled.valid(for: 1))
        precondition(!RepositoryScheduling(["scheduling_min_cpus": -1]).valid(for: 2))
        m.confirmRestartIfIdle(hidden: false)
        precondition(!m.preparingRestart)
        precondition(sent.last?.1["connection_id"] == "org/repo")
        m.receive(["command": "configure", "status": ["configured": true, "connection_id": "org/other"]])
        precondition(!m.errorMessage.isEmpty && m.lastCommand.isEmpty)
        precondition(repositoryParts(" https://github.com/test-org/project.git ") == ["test-org", "project"])
        precondition(repositoryParts("https://other.test/test-org/project").isEmpty)
        precondition(githubURL("https://github.com.evil.test/app") == nil)
        let token = tokenURL(["test-org", "project"], write: false, workflowRead: false, smart: true)
        precondition(
            token.contains("statuses=write") && token.contains("contents=read") && token.contains("actions=read"))
        let basic = tokenURL(["test-org", "project"], write: false, workflowRead: false)
        precondition(!basic.contains("statuses=") && !basic.contains("contents="))
        let reduced: [String: Any] = ["sharing": ["max_cpus": 6, "max_memory_mib": 32768, "cpus": 3, "memory_mib": 6144]]
        precondition(deviceCapacity(reduced, m).contains("Available 3 vCPU · 6 GiB"))
        precondition(deviceCapacity(reduced, m).contains("Smart Sharing limit 6 vCPU · 32 GiB"))
        precondition(deviceCapacity(["state": "unknown"], m).isEmpty)
        precondition(deviceCapacity(["capacity_known": true, "cpus": 1, "memory_mib": 1536], m) == "1 vCPU · 1536 MiB")
        m.chinese = true
        precondition(deviceCapacity(reduced, m).contains("智能共享上限"))
        precondition(stateName("waiting_for_load", m) == "等待设备负载恢复")
        precondition(stateName("waiting_for_disk", m) == "等待磁盘空间")
        precondition(stateName("different_arch", m) == "架构不匹配")
        checkSetup()
        checkExternalRepositoryChange()
        checkAccessAndInvites()
        checkWorkflows()
        checkDashboard()
        print("Passed Coordinator dashboard, setup, scheduling, navigation, access, invitation, workflow, URL and translation checks")
    }

    @MainActor private static func checkDashboard() {
        let model = NativePanelModel(role: "coordinator") { _,_ in }
        let empty = DashboardSummary(data: [:])
        precondition(!empty.visible && empty.localShare == "—" && empty.hostedCount() == "—")
        precondition(empty.data.price("net_usd") == "—")
        let firstScan = DashboardSummary(data: ["local_jobs":1,"hosted_jobs":1,"partial":true,"local_percent":50.0,"net_usd":0.0025])
        precondition(firstScan.visible && firstScan.localShare == "50.0%")
        precondition(firstScan.data.price("net_usd") == "US$0.0025")
        precondition(DashboardSummary(data: ["pool":["devices":1]]).visible)
        precondition(DashboardSummary(data: ["health":[["code":"github_sync","count":1]]]).visible)
        let unsynced = DashboardSummary(data: ["hosted_jobs":0, "local_percent":100, "hosted_synced_at":NSNull()])
        precondition(unsynced.localShare == "—" && unsynced.hostedCount() == "—")
        let pool: Record = ["online": 2, "reporting": 2, "used_cpus": 4, "max_cpus": 10, "used_memory_mib": 8192, "max_memory_mib": 15360]
        let data: Record = [
            "hosted_synced_at": "2026-08-10T03:04:05Z", "local_percent": 37.5,
            "today_hosted": 0, "hosted_jobs": 5, "net_usd": -0.006, "pool":pool,
            "local": ["run": ["p50": 30, "p95": 75], "total": ["p50":50]],
            "hosted": ["run": ["p50": 40, "p95": 60], "total": ["p50":0]],
        ]
        let summary = DashboardSummary(data: data)
        precondition(!summary.hasRoutedRuns && summary.comparisonData(routeOnly: true).countText("hosted_jobs") == "5")
        var scoped = data
        scoped["routed"] = ["hosted_jobs": 2, "net_usd": 0.021, "hosted_after_failure": 1,
                            "weighted_run_change_percent": 9.1, "weighted_total_change_percent": -11.3]
        let both = DashboardSummary(data: scoped)
        let routed = both.comparisonData(routeOnly: true)
        precondition(both.hasRoutedRuns && routed.countText("hosted_jobs") == "2")
        precondition(routed.price("net_usd") == "US$0.021" && routed.countText("hosted_after_failure") == "1")
        precondition(both.comparisonData(routeOnly: false).price("net_usd") == "−US$0.006")
        precondition(DashboardSummary.change(routed.number("weighted_run_change_percent")) == "+9.1%")
        precondition(DashboardSummary.change(routed.number("weighted_total_change_percent")) == "-11.3%")
        precondition(DashboardSummary.change(nil) == "—")
        precondition(summary.localShare == "37.5%")
        precondition(summary.hostedCount() == "5" && summary.hostedCount(today: true) == "0")
        precondition(summary.data.price("net_usd") == "−US$0.006")
        precondition(summary.delta("run", percentile: "p50") == "-25.0%")
        precondition(summary.delta("run", percentile: "p95") == "+25.0%")
        precondition(summary.delta("total", percentile: "p50") == "—")
        precondition(summary.delta("setup", percentile: "p50") == "—")
        precondition(DashboardSummary.shared(pool, memory: false) == "4 / 10 vCPU")
        precondition(DashboardSummary.shared(pool, memory: true) == "8.0 / 15.0 GiB")
        precondition(DashboardSummary.shared(["reporting":0], memory: true) == "—")
        var partialPool = pool
        partialPool["online"] = 3
        precondition(DashboardSummary.shared(partialPool, memory: false) == "4 / — vCPU")
        let missing: Record = ["p50":NSNull(), "p95":0]
        precondition(missing.seconds("p50") == "—" && missing.seconds("p95") == "0 s")
        for code in ["offline", "disk", "device_error"] {
            precondition(DashboardHealth(code: code, model: model).destination == .devices)
        }
        precondition(DashboardHealth(code: "github_auth", model: model).destination == .github)
        precondition(DashboardHealth(code: "github_sync", model: model).destination == nil)
        precondition(DashboardHealth(code: "hosted_sync", model: model).destination == .jobs)
        precondition(DashboardHealth(code: "cleanup", model: model).destination == .jobs)
        precondition(DashboardHealth(code: "hosted_after_failure", model: model).destination == .jobs)
        model.chinese = true
        precondition(DashboardHealth(code: "history", model: model).button == "任务记录…")
        precondition(DashboardHealth(code: "disk", model: model).message.contains("磁盘"))
    }

    @MainActor private static func checkSetup() {
        var requests: [String] = []
        let m = NativePanelModel(role: "coordinator") { command, _ in requests.append(command) }
        precondition(SetupStep.next(m) == .github)
        m.status = ["github_connections": [["auth_mode": "app", "id": "1", "paused": true]]]
        precondition(SetupStep.next(m) == .github)
        m.status = ["github_connections": [["auth_mode": "app", "id": "1"]]]
        precondition(SetupStep.next(m) == .repositories)
        m.status = ["configured": true, "connections": [["id":"a/b", "repository":"a/b", "selected":true]]]
        precondition(SetupStep.next(m) == .devices)
        m.datasets = ["readiness":["members":1], "smoke":["status":"no_test"]]
        precondition(SetupStep.next(m) == .test)
        m.datasets["smoke"] = ["status":"running"]
        precondition(SetupStep.next(m) == nil)

        let names: Set<String> = ["org/alpha", "org/zeta", "org/beta"]
        precondition(repositoryOrder(names, first: "org/zeta") == ["org/zeta", "org/alpha", "org/beta"])
        precondition(repositoryOrder(names, first: "org/beta").first == "org/beta")
        precondition(repositoryOrder(names, first: "org/removed") == names.sorted())
        precondition(repositoryOrder([], first: "org/removed").isEmpty)

        for command in ["invite", "pool-save", "github-connect", "github-import", "connection-add"] {
            m.perform(command)
            precondition(m.performingAction && m.busy)
            m.receive(["command":command, "disconnected":true])
            precondition(m.disconnected && m.busy && !m.performingAction && !m.errorMessage.isEmpty)
            let count = requests.count
            m.perform(command)
            precondition(requests.count == count)
            m.refresh(manual:true)
            precondition(requests.last == "refresh")
            m.receive(["command":"refresh", "status":m.status])
            precondition(!m.busy && !m.errorMessage.isEmpty)
        }
    }

    @MainActor private static func checkExternalRepositoryChange() {
        var requests: [(String, [String: String])] = []
        let m = NativePanelModel(role: "coordinator") { requests.append(($0, $1)) }
        let original: Record = ["configured":true, "connection_id":"org/a", "repository":"org/a"]
        let next: Record = ["configured":true, "connection_id":"org/b", "repository":"org/b"]
        let changed: Record = ["command":"refresh", "status":next, "datasets":["queue":["count":2]]]
        m.receive(["command":"refresh", "status":original, "datasets":["queue":["count":1]]])
        m.navigate(.repository)
        m.repositoryEdited = true
        m.receive(changed)
        precondition(m.status.value("connection_id") == "org/a" && m.externalRepository == "org/b")
        precondition(m.repositoryEdited && m.datasets["queue"]?.value("count") == "1")
        m.resumeEditingRepository()
        precondition(requests.count == 1 && requests.first?.0 == "connection")
        precondition(requests.first?.1 == ["action":"switch", "id":"org/a"])
        m.receive(["command":"connection", "status":original])
        precondition(m.externalRepository == nil && m.repositoryEdited)
        m.receive(changed)
        m.discardForExternalChange()
        precondition(m.showDiscard && m.repositoryEdited && m.status.value("connection_id") == "org/a")
        m.discardAndNavigate()
        precondition(m.externalRepository == nil && !m.repositoryEdited && m.section == .repository)
        precondition(m.status.value("connection_id") == "org/b" && m.datasets["queue"]?.value("count") == "2")
        precondition(requests.count == 1)
    }

    @MainActor private static func checkAccessAndInvites() {
        let m = NativePanelModel(role: "coordinator") { _,_ in }
        let first = DataRow(id: "11111111abc", record: ["name":"Mac", "active_assignments":2])
        let other = DataRow(id: "22222222xyz", record: ["name":"Mac"])
        precondition(first.deviceName != other.deviceName && first.revokeWarning(m).contains("11111111"))
        precondition(first.revokeWarning(m).contains("2") && first.revokeWarning(m).contains("interrupts"))
        precondition(other.revokeWarning(m).contains("unknown"))
        let pending = DataRow(id:"issued", record:["status":"pending","can_copy":true,"recipient":"Alex"])
        precondition(pending.canCopyInvite && pending.inviteName(m) == "Alex")
        let unavailable = DataRow(id:"offline", record:["status":"pending"])
        precondition(unavailable.pendingInvite && !unavailable.canCopyInvite)
        for status in ["used", "expired", "revoked"] {
            let row = DataRow(id:status, record:["status":status,"can_copy":true])
            precondition(!row.canCopyInvite && !row.pendingInvite)
        }
        m.chinese = true
        precondition(other.revokeWarning(m).contains("未知") && first.revokeWarning(m).contains("中断"))
    }

    @MainActor private static func checkWorkflows() {
        let m = NativePanelModel(role: "coordinator") { _,_ in }
        for mode in WorkflowMode.allCases {
            precondition(WorkflowMode(smart:mode.needsRoute, hosted:mode.usesVariable) == mode)
        }
        precondition(WorkflowMode(smart:true, hosted:true) == .mixed)
        precondition(workflowDestination(["routing":"conditional"], smart:true, model:m).contains("original runner"))
        precondition(workflowDestination(["routing":"variable"], smart:true, model:m).contains("SPAREMILL_HOSTED"))
        precondition(workflowDestination(["routing":"local"], smart:true, model:m).contains("route"))
        precondition(workflowDestination(["routing":"manual"], smart:true, model:m) == "Review manually")
        precondition(SmokeWorkflow.missing.link == "new_file_url")
        precondition(SmokeWorkflow.disabled.link == "actions_url")
        precondition(SmokeWorkflow.ready.link == "file_url")
        m.chinese = true
        precondition(SmokeWorkflow.disabled.action(m).contains("启用"))
        precondition(workflowDestination(["routing":"conditional"], smart:false, model:m).contains("保留原环境"))
    }
}

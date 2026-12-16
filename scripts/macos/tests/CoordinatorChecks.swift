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
        precondition(!saved.enabled && !saved.valid(for: 1) && saved.valid(for: 2))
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
        print("Passed coordinator-only simulated scheduling, navigation, stale target, scope, URL and translation checks")
    }
}

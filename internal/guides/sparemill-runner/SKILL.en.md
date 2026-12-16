---
name: sparemill-runner
description: Manage an employee's SpareMill team connections, reserve CPU and memory for local use, and check, start, or pause sharing at the employee's request.
---

# Manage sharing on this computer

[简体中文](SKILL.md) · **English**

For a first installation on a Mac, use the company's `sparemill-runner-macos-universal.pkg`. The macOS installer includes both Runner and Multipass and asks for administrator authorization.

Use the employee's own OS account. The macOS installer places the CLI at `/Applications/SpareMill Runner.app/Contents/MacOS/sparemill-runner`. Quote this path when running commands. On Linux, use `./sparemill-runner` from the extracted package. Pass the commands below as arguments to that executable.

Start with `status --json` and check pairing, reserved resources, and sharing state. The CLI connects to the local service or starts it and uses the same settings as the desktop panel. Use the CLI to inspect state. The underlying files can contain device credentials.

## Manage team connections

One Runner can connect to multiple teams. Each Coordinator administrator selects eligible devices for each repository. Pairing alone may leave this computer outside a Runner Pool. Check `--version` and `status --json` before changing team connections. Identify the intended team by `coordinator_url` and use its local `connections[].id` for changes. Keep the account, data directory and existing pairings.

- To add another team, use **Team Connections → Add Coordinator…** or `pair --add --url HTTPS_ADDRESS --name DEVICE_NAME --code-stdin`. Use the secure input procedure below. Plain `pair` can replace the primary connection. If sharing is on, the new team can send jobs immediately. Respect any timed pause and wait until it ends unless the employee wants to cancel it.
- Each enabled team uses the same host reservations, power and idle policy, and schedule. Never add capacity figures across teams. Check `connections[].active_leases` for each team's jobs, including guests in setup and cleanup. `connection switch --id TEAM_ID` selects the primary Coordinator while other enabled teams remain eligible.
- Use `connection pause --id TEAM_ID` or `connection resume --id TEAM_ID` to control one team. Global `start` and `pause` apply to the Mac. When `activity=waiting_for_connection` all teams are paused. Resuming one team respects a global pause.
- Use `connection disconnect --id TEAM_ID` only when the employee wants to remove the local pairing. If `draining` is true, wait for all that team's jobs and VM cleanup, then check `status --json` for removal. Rejoining requires a new invitation. The administrator can separately revoke the device on that Coordinator.

## Pair the device and reserve resources

1. For the first pairing, use the Coordinator device API's HTTPS address and the one-time code supplied by IT. Skip pairing if the device is already paired with that Coordinator. Run `pair --url HTTPS_ADDRESS --name DEVICE_NAME --code-stdin`, quoting device names that contain spaces. Supply the code through standard input using a secure local input method. If the tool records input, have the employee use the local panel. Keep credentials out of chat, command arguments, and logs.
2. Use the employee's chosen values, for example `reserve --cpu 4 --memory 8GiB`. These resources are reserved for the employee's own work. Changes saved during a job apply to the next job. For idle-only or weekday overnight admission add `--idle-only=true` or `--schedule weekdays@18:00-08:00`. Use `--idle-only=false` or `--schedule off` to clear that condition. After first pairing, keep sharing paused unless the employee also asks to start it.
3. When the employee asks to accept new jobs only on external power, add `--only-on-ac=true` to the same `reserve` command. Use `--only-on-ac=false` to turn the preference off. Omitting the option retains the existing setting. Run `status --json` again to confirm pairing, reservations and `only_on_ac`. An employee with a paired device can also adjust these settings in the local panel.

## Set and monitor concurrency

- One job runs at a time by default. If the employee requests more, keep their current reservations and add `--max-runners 2` to `reserve` for two concurrent VMs. The limit is 1–4 across all teams. Reducing it lets existing jobs finish. Omitting the flag preserves the setting. Available CPU, memory and disk may limit concurrency further.
- Warm Pool defaults to off. If requested, preserve the current reservations and add `--warm-pool 1` to `reserve`. Use 0 to disable it and never exceed `max_runners`. A guest takes one slot, 2 vCPUs and 3 GiB plus 512 MiB of overhead from the start. Report `local_activity.warm_ready` out of `local_activity.warm_vms` separately from jobs.
- In `status --json`, verify `max_runners`. Report `local_activity.running_count` and `local_activity.elapsed_seconds` for the oldest live Runner. A VM can still be preparing or cleaning up when the count is zero. Report remaining capacity once for the whole computer.
- On Mac, if `vm_capacity` is present, describe `additional` as a hardware estimate at `example_cpu` and `example_memory_mib`, never a guaranteed job count. For a disk limit, compare `disk_free_mib` with `disk_required_gib` for the next VM only when `disk_known` is true. Do not delete files.
- Docker builds use rootless Docker inside the disposable VM. No host Docker installation is needed. GitHub cache recipes, optional paid routing and job estimates are managed through Coordinator. Do not infer job details or cloud charges from local activity.

## Start, pause, and check sharing

- **Start sharing.** When the employee chooses to share, run `start --json`, then check `status --json`. For first-time setup in the panel, paste the administrator's entire invitation into **团队邀请** (Team invitation). Choose **配对并开始共享** (Pair and start sharing) to accept jobs immediately, or **仅配对** (Pair only) to start later. Both the device name and resource reservations have defaults. If sharing fails after pairing, keep the existing pairing. For `multipass_state=missing`, use the panel's official installer link or contact IT. For `access_denied`, have the administrator authorize the account the employee uses every day. For `unavailable`, have IT check the local service and account access. Then retry **开始共享** (Start sharing).
- **Pause new jobs.** Run `pause --json` for an indefinite pause. For a timed pause use `pause --for 1h` or `pause --until tomorrow` (09:00 local) and verify `resume_at`. An active job continues to completion. If the employee wants to wait until the machine is idle, poll `status --json`. The `draining` state means a job is finishing. Report that sharing has paused when the state reaches `paused`. If an error occurs, report the observed state.
- **Check status.** Use `state` to report whether sharing is enabled or which execution phase the device has reached. The value `accepting` means sharing is enabled. Use `activity` for more detail. The values `connecting`, `waiting_for_capacity`, and `waiting_for_job` mean the device is connecting, waiting for capacity, or polling for a job. The activity `waiting_for_power` indicates that the device is waiting for confirmed external power. `waiting_for_disk` indicates that VM storage has insufficient space or could not be checked. Runner rechecks while sharing is on. If the employee paused sharing, they choose when to resume. Include `message` when it explains the state. Report `shareable_cpu` and `shareable_memory_mib` when `capacity_known` is true. For example, sharing can be enabled with zero CPU available for jobs. If capacity is unknown, say the device has no current measurement.
- **Give IT a diagnostic report.** Run `diagnostics --json` or use **复制诊断信息** (Copy diagnostics) in the panel. `pairing_result` records the latest pairing attempt in this process. If it reads `invitation_rejected`, ask the administrator for a fresh invitation. `coordinator_state` records the latest heartbeat outcome. For `unreachable`, check the company network or VPN. Use `pairing_issue` or `connection_issue` to distinguish DNS, port, certificate and access problems. Ask the administrator to verify the invitation’s HTTPS endpoint on the Coordinator. Runner needs no port forwarding. For `access_denied`, have the administrator check the device's Coordinator authorization. Share this redacted report.
- **Explain why a particular job is waiting.** Use Coordinator observations supplied by the administrator or which you are authorized to read. Compare the device's latest architecture, available capacity, and report time in `devices` with the job's labels and queue reason in `queue` and the repository's VM size. With only Runner status, report what this device has observed. An idle device may be waiting for a matching job. Confirm assignment using the runner identity reported by GitHub.

# <img src="docs/images/sparemill.svg" width="42" height="42" align="middle" alt=""> SpareMill

**English** · [简体中文](README.zh-CN.md) · [Product tour](https://rx1223.github.io/sparemill/)

**Run GitHub Actions on the spare capacity of your team’s work computers.** Employees choose how much CPU and memory to share and when to pause. A self-hosted **Coordinator** assigns jobs from trusted private repositories to paired devices. Each **Runner** creates a fresh Ubuntu 24.04 VM per job and deletes it along with its disk afterward.

> [!NOTE]
> **[SpareMill v0.25.0](https://github.com/rx1223/sparemill/releases/tag/v0.25.0)** compares local and GitHub Hosted costs and timings, flags device health issues and offers shorter routing windows for warm pools.

## Mac quick start

[Download the apps](#downloads) · [I have a team invitation](#share-a-computer) · [I manage CI](#set-up-the-coordinator)

**[Watch the full walkthrough · 1:52](https://rx1223.github.io/sparemill/watch/en/)** · [Download MP4 · 9.9 MB](docs/videos/SpareMill-Quickstart-En.mp4?raw=1)

| Start here | What you'll see |
| --- | --- |
| **[0:04](https://rx1223.github.io/sparemill/watch/en/#t=4) · Administrator** | Connect GitHub, choose a repository and Runner Pool, then invite a Mac. |
| **[0:32](https://rx1223.github.io/sparemill/watch/en/#t=32) · Employee** | Paste the invitation, check the host and decide how much to share. |
| **[0:48](https://rx1223.github.io/sparemill/watch/en/#t=48) · First job** | Add `runs-on: sparemill`, watch the job finish and see the VM disappear. |
| **[1:02](https://rx1223.github.io/sparemill/watch/en/#t=62) · Troubleshooting** | Check free disk space and see how optional Smart Fallback routes the remaining work. |
| **[1:20](https://rx1223.github.io/sparemill/watch/en/#t=80) · Smart Sharing** | Let Runner adjust how much it shares as your computer gets busy. |
| **[1:27](https://rx1223.github.io/sparemill/watch/en/#t=87) · Smart Scheduling** | Enable automatic placement for a repository and set the minimum vCPUs per VM. |
| **Two-Mac simulation** | Compare [2 jobs (1:35)](https://rx1223.github.io/sparemill/watch/en/#t=95) with [8 jobs (1:41)](https://rx1223.github.io/sparemill/watch/en/#t=101) and see which jobs need hosted fallback. |

The walkthrough uses sample data and illustrates GitHub approval, scheduling and routing. The simulation shows allocations. Actual runtimes depend on the workload.

**Original walkthrough · 1:20** — Play it below. The full video above adds Smart Sharing and Smart Scheduling.

https://github.com/user-attachments/assets/eac35d60-69e8-41ba-b12e-077195580c44

<details>
<summary>Copy the workflow from the video</summary>

Save this as `.github/workflows/quick-check.yml` in a connected private repository. Push it to the default branch and open **Actions → Quick check**. The job prints the VM architecture. This short example triggers on every push. For ongoing use, filter the trigger to branches your Coordinator accepts.

```yaml
name: Quick check
on: push

jobs:
  test:
    runs-on: sparemill
    steps:
      - run: uname -m
```

</details>

[Manage repositories](#manage-multiple-repositories) · [Assign Runner Pools](#assign-runner-pools) · [Join multiple teams](#pause-change-teams-or-disconnect) · [GitHub-hosted fallback](#optional-github-hosted-fallback) · [Caches and job insights](#caches-and-job-insights)

## Downloads

| I want to… | macOS | Linux |
| --- | --- | --- |
| [Share my computer](#share-a-computer) with a team invitation | [Runner installer · .pkg](https://github.com/rx1223/sparemill/releases/download/v0.25.0/sparemill-runner-macos-universal.pkg) | [ARM64](https://github.com/rx1223/sparemill/releases/download/v0.25.0/sparemill-runner-linux-arm64.tar.gz) · [x64](https://github.com/rx1223/sparemill/releases/download/v0.25.0/sparemill-runner-linux-x64.tar.gz) |
| [Connect a repository and invite devices](#set-up-the-coordinator) from an always-on host | [Coordinator app · .zip](https://github.com/rx1223/sparemill/releases/download/v0.25.0/sparemill-coordinator-macos-universal.zip) | [ARM64](https://github.com/rx1223/sparemill/releases/download/v0.25.0/sparemill-coordinator-linux-arm64.tar.gz) · [x64](https://github.com/rx1223/sparemill/releases/download/v0.25.0/sparemill-coordinator-linux-x64.tar.gz) |

> [!IMPORTANT]
> The Mac apps and installer lack Apple Developer ID signatures and notarization. macOS may block downloaded copies. Follow your organization’s installation policy and verify the [SHA-256 checksums](https://github.com/rx1223/sparemill/releases/download/v0.25.0/SHA256SUMS.txt). SpareMill signs the Mac update feeds and archives separately with Ed25519.

On macOS 14 or later, run the Runner installer or unzip Coordinator and move the app to Applications. Open **SpareMill Runner** or **SpareMill Coordinator** from Applications. When macOS uses Simplified Chinese, Finder shows **余力共享端** and **余力管理端**, respectively. Reopen either app from the menu bar.

Each Mac app starts in English and saves its own language preference. Choose **Settings → General → Language** to switch to 简体中文. This setting changes the interface while Finder follows the system language.

On Linux, the desktop launchers open the control panel in your browser. Use the language button at the top to switch languages.

<details>
<summary>Upgrading an existing installation</summary>

On a Mac running v0.16.2 or later, use [Software Updates](#mac-app-updates). For earlier versions or a manual upgrade, download the packages above. Pause new jobs, wait for active jobs to finish and quit the old apps from the menu bar. Upgrade Runner first, then Coordinator. Keep the same operating system account and data directory to retain pairings, repository settings and resource reservations. Existing workflows can keep the labels `local-ci-arm64` and `local-ci-x64`.

</details>

### Open at login on Mac

In Runner or Coordinator, turn on **General → Open at Login** to start that app when you sign in to macOS. Each app has its own setting. Both default to off.

To start sharing at login, pair Runner with a team, enable **Open at Login**, then turn on **Share at Login**. This separate switch is off by default. Opening Runner manually won’t trigger it. Runner still respects paused teams, sharing hours and resource limits.

A timed pause keeps its original end time across logins. Pausing sharing indefinitely turns off **Share at Login**. Turn it back on when you want to share automatically again.

### Mac app updates

Open **Software Updates → Check for Updates** in either app. You can check before pairing, without signing in to GitHub or providing a token. Starting with v0.19.0, each app uses a [GitHub Pages feed](https://rx1223.github.io/sparemill/) with one static request per check. Downloads stay on [GitHub Releases](https://github.com/rx1223/sparemill/releases).

- **Mac apps from v0.24.0** — **Check for Updates** only checks for a new version. Choose **Install When Idle** to pause new work and restart after jobs and cleanup finish. This affects this Mac in Runner and all connected repositories in Coordinator. **Automatically update when idle** keeps your existing automatic update preference.
- Automatic updates are optional and off by default. Each app stores its own preference. If macOS requests administrator approval, follow the prompt during installation.
- **Update schedule.** Enabling checks runs one immediately. Later launches wait 15–120 seconds, then checks run about every 6–6½ hours. **Software Updates** shows the next check in local time. If the service limits requests, the app waits for the server’s deadline and adds a short random delay. Without a deadline it gradually increases the wait. Restarting preserves the wait. With automatic checks off, the app shows when you can check again and leaves the retry to you.
- **v0.17.0 and earlier.** Once an update is ready, let active jobs finish. Quit from the menu bar and reopen the app from Applications once to complete the upgrade. Closing the window leaves the app running. On reopening, the app waits for the old background service to become idle before switching versions. If you were sharing before the upgrade, choose **Start Sharing** to resume.
- **In v0.18.0–v0.23.0**, both manual and automatic checks can start the update. Runner pauses new jobs on this computer. Coordinator pauses new assignments across all repositories. Each app waits for active jobs and VM cleanup to finish before restarting.
- **From v0.20.0**, an unsaved resource or repository draft also delays automatic restart, even if the window is closed. Save or revert your changes to resume the idle check.
- **Starting with v0.21.0**, a reminder appears in the lower-right corner of the screen when a verified update is ready. Once the app is idle, a 20-second countdown starts. Choose **Update Now** to skip the countdown or **Later** to postpone the restart.
- **To keep taking jobs**, choose **Later** in the reminder or **Postpone Restart** in **Software Updates**. To resume the update, choose **Software Updates → Restart When Idle**. This affects only the current update. If you quit manually, the staged update can install on exit. Reopen the app yourself.
- **After a successful automatic restart**, sharing resumes if it was on. Paused devices stay paused, and timers keep their original deadlines. Pairings, resource limits and repository settings are preserved.

Confirm **Installed version** in **Software Updates**. Update Multipass separately. Linux hosts use the archives above.

## Share a computer

1. **Install Runner.** On macOS 14 or later, use the employee installer for Apple Silicon or Intel. It includes Multipass, the service that creates the VMs, and asks for administrator approval. Open **SpareMill Runner** from Applications. On Linux, extract the package for your architecture and open `start-runner`. Linux hosts need Multipass and hardware virtualization.
2. **Join your team.** Connect to the company network or VPN. Paste the entire invitation from your administrator and check the displayed host. Choose **Pair and start sharing** to take jobs, or **Pair only** to start later.
3. **Pause whenever you need the computer.** In the Mac app choose **Pause sharing** and select a duration. In the browser panel choose **Pause new jobs**. A running job finishes and its VM is removed. Closing the panel leaves Runner sharing in the background. Quitting Runner interrupts current work. A timed pause survives a restart. A manual pause lasts until you resume.

**On Mac**, choose **Paste invitation** in **Team Connections**. If your team is offline after you reconnect to the VPN, click **Check connections**. To adjust what you keep for yourself, open **Resources & Schedule** and select **Save changes**. You can switch pages without losing the draft. For a short break, choose **Pause for 15 minutes** from the menu bar.

### Smart Sharing

Starting with v0.22.0, choose **Resources & Schedule → Sharing mode → Smart** in Runner, then **Save changes**. Fixed remains the default. No workflow edits are needed. While sharing, **Local capacity** shows the configured ceiling, what is available now and why it changed. Coordinator shows the same limits in **Devices & Invitations**.

Runner samples the host every three seconds. It allows less new work during interactive use, CPU load or memory pressure. Sustained CPU saturation, critical memory pressure, rapid swap growth or high Mac thermal pressure pause new jobs. After a load pause, Runner waits for 15 seconds of stable readings before reopening capacity. A missing or stale sample also holds new work until readings are available. Existing jobs keep their VM specifications and leases. They still share physical hardware with local apps.

All teams share one budget, including prewarmed VMs. The Mac sampler credits CPU and resident memory only for guests it can identify as its own. Unknown usage counts toward host load. Linux uses CPU and swap counters and memory pressure when available. Only limits, offers and a short reason go to active Coordinators. Raw samples stay on the device.

For the CLI, add `--smart-sharing=true` or `--smart-sharing=false` to the existing `reserve` command, keeping your CPU and memory reservations. Inspect `sharing` with `status --json` while sharing.

### Start VMs on demand

**By default, no VM runs between jobs.** Warm Pool is off. Runner starts a VM when a job arrives and keeps a stopped Ubuntu 24.04 template on disk afterward. The stopped template uses no CPU, memory or parallel slot. All connections on this Runner share it, with no workflow changes.

The first eligible job builds the template with verified copies of GitHub Actions Runner, Node.js 22.23.4 and pnpm 10.16.1. Runner clones it for each job and sets the requested CPU and memory before boot. For example, one team can run a 2 vCPU, 3 GiB job and another can request 4 vCPUs and 8 GiB from the same template. Each job still needs enough shared capacity.

Runner verifies the clone before passing it one-time credentials. It deletes the job VM and its disk afterward. The template never receives GitHub credentials or repository files. Runner rebuilds it on the next eligible use after seven days or when the image recipe changes.

Jobs that require Docker, less than 1 GiB of memory or a different Actions runner build start from a fresh Ubuntu installation. Runner can also start this way if Multipass lacks cloning support or there is enough space for a job VM only. Keep workflow setup steps for required tools and versions.

### Keep a VM ready for the next job

On a dedicated CI computer, you can set **Resources & Schedule → Warm Pool** to **1** to keep a VM running for jobs that request 2 vCPUs and 3 GiB without Docker. Set it back to **0** to keep only the stopped template.

- Each VM uses **one parallel slot, 2 vCPUs and 3 GiB of memory**, plus 512 MiB of virtualization overhead, from the start of preparation. Two need 4 vCPUs and 7 GiB. All teams share the same pool. A matching job takes over a ready VM in its existing slot. Other sizes can still use the template on demand.
- Runner respects your schedule, power and idle settings. Unused VMs expire after four hours. Pausing sharing releases idle VMs while active jobs finish.
- In the CLI, add `--warm-pool 1` to `reserve` with your existing CPU and memory reservations. The target `warm_pool` cannot exceed `max_runners`. In `status --json`, `local_activity.warm_ready` counts ready VMs, and `local_activity.warm_vms` also includes VMs under preparation. Both are separate from running jobs.

### Why can't another VM start?

Check **Overview → Local capacity** on Mac. **Additional VMs** estimates how many more 2 vCPU, 3 GiB jobs could fit under the saved limits. Actual requests vary. Power, idle time and sharing hours also affect when Runner accepts work.

| VMs already on this Mac, including setup and cleanup | 0 | 1 | 2 | 3 |
| --- | ---: | ---: | ---: | ---: |
| Free space needed on the Multipass volume to start one more | 25 GiB | 45 GiB | 65 GiB | 85 GiB |

Building the template needs an extra 20 GiB of free space. With no active VMs that means 45 GiB for the first build. Reusing a stopped template follows the table above.

For example, two VMs are active and you still have 2 CPU cores and 11.5 GiB of memory to share. With 40 GiB of free space, the third VM needs another 25 GiB. Runner allows for each VM disk to grow to 20 GiB and reserves 5 GiB for the host. It checks again automatically as jobs finish. You can also choose **Show Storage Settings…** to review disk usage.

### Pause, change teams or disconnect

Open **Team Connections** on Mac or **Team connections** in the browser. One Runner shares a single CPU and memory budget, power policy and schedule across all enabled teams. It checks teams in turn. **Resources & Schedule → Maximum parallel VMs** defaults to one, including after an upgrade. Choose up to four. A lower limit applies to new jobs and lets existing VMs finish. Two teams seeing 4 vCPUs and 8 GiB available are seeing the same capacity.

| To… | On Mac |
| --- | --- |
| Join another team | Choose **Add Coordinator…**, paste the full invitation and confirm the host. This keeps your existing pairings. If sharing is on, the new team can send jobs immediately. Let any timed pause expire first. Switching to an indefinite pause also turns off **Share at Login**. |
| Pause one team | Click **Pause** beside its address. **Resume** lets that team send new jobs again when sharing is on. **Overview → Pause sharing** pauses all teams. |
| Change the primary team | Click **Make Primary**. Other enabled teams can still send jobs. The current job finishes with its original Coordinator. |
| Leave a team | Choose **… → Disconnect…** and confirm. Runner stops taking new jobs from that team, finishes any current job and removes the local pairing after cleanup. Rejoining requires a fresh invitation. |
| Repair a pairing | From v0.24.0, pause just that team, wait for cleanup, then choose **Pair again…** with a fresh invitation. Choose **Resume** when ready. Other teams can keep working. In v0.23.0, make the team primary, pause sharing on this Mac, wait for cleanup and choose **Pair primary again…**. |

**Remove remote access separately.** Revocation can interrupt running jobs across all repositories on that Coordinator. For a planned removal, pause sharing in Runner and wait for cleanup first. Then use **Devices & Invitations → … → Revoke device access…** on the original Coordinator and confirm. Rejoining requires a fresh invitation.

<details>
<summary>English and Simplified Chinese controls in the Mac apps</summary>

| App | English | 简体中文 |
| --- | --- | --- |
| Runner | Team Connections / Add Coordinator… | 团队连接 / 添加管理端… |
| Runner | Make Primary / Pair again… | 设为主连接 / 重新配对… |
| Both | Pause / Resume / Disconnect… | 暂停 / 恢复 / 断开连接… |
| Runner | Pair and start sharing / Pair only | 配对并开始共享 / 仅配对 |
| Runner | Start sharing / Pause sharing | 开始共享 / 暂停共享 |
| Coordinator | GitHub Connections / Connect with GitHub | GitHub 连接 / 连接 GitHub |
| Coordinator | Connect Existing GitHub App… / Check Installations | 连接已有 GitHub App… / 检查安装实例 |
| Coordinator | Replace Private Key… / Move to Keychain… | 更换私钥… / 移至钥匙串… |
| Coordinator | Repositories / Add Repositories… / Switch | 仓库 / 添加仓库… / 切换 |
| Coordinator | Runner Pools / Create Pool… | Runner 池 / 创建 Runner 池… |
| Coordinator | Continue installation / Verify and Save | 继续安装 / 验证并保存 |
| Coordinator | Devices & Invitations / Invite Devices… | 设备与邀请 / 邀请设备… |
| Coordinator | Check Workflow… / Run Test | 检查工作流… / 运行验收 |
| Both | Software Updates / Check for Updates / Install When Idle | 软件更新 / 检查更新 / 空闲时安装 |

![Runner’s Team Connections panel with a masked invitation, a Coordinator host preview and two pairing options](docs/images/runner-invitation.png)

*The invitation preview shows which Coordinator this computer will join.*

</details>

<details>
<summary>Resource limits, Multipass and pairing help</summary>

**Local activity.** The Runner overview and Mac menu show the active count on this device, elapsed time and total vCPUs and memory allocated. The timer tracks the oldest active temporary Runner, including time waiting for GitHub. VM setup is shown separately. The same counters are available under `local_activity` in `status --json`. They omit repository names, job details and logs.

Open **Resources & Schedule** on Mac to change your limits. Save new CPU and memory reservations while a job runs. The next job uses the new limits and the current VM keeps its assigned size. Runner reserves about half the logical CPUs and memory for the employee by default, plus 512 MiB per VM for virtualization overhead. Reserving 10 GiB on a 16 GiB host leaves up to 5.5 GiB for a VM. Runner lowers the offer when less memory is available. The vCPU limit sets how many virtual CPUs the job’s VM can use. Foreground apps and the VM share the physical processors.

Enable **Only accept new jobs on external power** to keep a laptop from picking up work on battery. You can also require 15 minutes of inactivity and select a daily or weekday time window. Times are local to the device. For overnight windows the start day counts. macOS measures time since input. Linux uses the active local graphical session’s idle report and waits if that signal is unavailable. Returning to the computer stops new admissions while the current job finishes.

The Mac installer bundles Multipass 1.17.2, can install offline and reuses an existing complete Multipass installation. The first job needs network access for the Ubuntu image and dependencies. The standalone Runner ZIP and Linux package offer an official Multipass download link if the runtime is missing. The employee’s usual account needs permission to access the local service. [Multipass account authentication](https://canonical.com/multipass/docs/latest/explanation/authentication/)

If you received an address and a code separately, enter the address under **Connection options** on Mac or in the browser’s separate-code settings. You can keep the default computer name. For an expired invitation, ask for a fresh one. If the runtime check fails after pairing, follow the panel’s instructions and choose **Start sharing** to retry. **Diagnostics for IT** lets you copy the pairing, network and resource status. The report excludes names, addresses, invitations and credentials.

</details>

## Set up the Coordinator

1. **Connect GitHub.** On Mac, open **SpareMill Coordinator → GitHub Connections**. On Linux, run `start-coordinator` and open **GitHub Connections**. [Create a GitHub App](#connect-with-a-github-app), [use an existing App](#use-an-existing-github-app) or add a [fine-grained personal access token (PAT)](#connect-with-a-pat).
2. **Choose private repositories.** Use [Repositories](#manage-multiple-repositories) to add the private repositories you approved for the App. A PAT connects one repository. Verify each repository's VM settings. The initial defaults are 2 vCPUs and 3072 MiB.
3. **Invite your team.** On Mac, choose **Devices & Invitations → Invite Devices…**. In the browser panel, open **Invite employee devices**. Enter the HTTPS address of the device API on your company network or VPN. If your team uses Tailscale, you can detect an existing Serve address or set up Serve here. Enter a count (1–50) or one recipient per line. Send each person their own invitation privately. Each invitation works once and expires after ten minutes. Pending invitations keep their original expiry after a restart. You can reissue or revoke them individually and revoke paired devices independently.
4. **Allow devices to accept work.** [Assign a Runner Pool](#assign-runner-pools). Newly connected repositories default to **No devices**. Existing repositories retain access to **All devices** on upgrade.

**Check readiness on Mac.** Select the repository, then open **Overview → Ready for job defaults**. With Smart Scheduling on, **Ready at minimum size** counts devices in the assigned pool that can accept the smallest allowed job. One device may run several VMs. If the count is zero, check the reason under the count and open **Devices & Invitations**. Use **Jobs** to search by workflow, device, job ID or outcome. Save repository changes with **Verify and Save** before switching.

<details>
<summary>Set up a network route or test both apps on one computer</summary>

On Mac, choose **Devices & Invitations → Invite Devices… → This Mac** to generate a loopback invitation. In the browser panel, choose **Single-computer test or pairing code → Generate single-computer test invitation**.

**Company network or VPN.** Give Coordinator an internal HTTPS address such as `https://ci.example.com`. Configure the HTTPS reverse proxy on the Coordinator host to forward to `http://127.0.0.1:8787` and preserve request and response headers. Restrict access to approved employee devices. Keep port 8786, the admin panel, local. Runner needs only a reachable device address and a pairing code. A complete invitation contains both.

**Check the address.** Choose **Check address** to test the HTTPS route. Coordinator repeats the check before issuing or reissuing an addressed invitation. The check sends a one-time challenge through the pairing endpoint, without a pairing code or device credential. A failed check leaves existing invitations intact. It verifies the route from Coordinator. Employee DNS and network access can still differ. If the proxy can only be reached from employee devices, select **Pairing code only** and share the verified address separately.

**Optional Tailscale setup.** On the Coordinator computer, expand **Use installed Tailscale (optional)**. Choose **Detect Tailscale address** to read an existing route or **Set up Serve…** to confirm a persistent private HTTPS route to the device API. SpareMill uses your installed [Tailscale app](https://tailscale.com/docs/reference/tailscale-cli?tab=macos). It tries 8443 and then 10000, preserves existing routes and never enables Funnel. If prompted, ask a tailnet administrator to enable MagicDNS and HTTPS. Certificate logs may include the machine’s DNS name. For a new certificate, wait briefly and check the address again. Send the resulting full `.ts.net` URL with its port in the invitation. No Serve setup is needed on Runner. [Tailscale Serve](https://tailscale.com/docs/reference/tailscale-cli/serve)

`No serve config` means that this machine has no Serve route. Check on the Coordinator host. If your team already uses a company HTTPS proxy, enter that address directly.

</details>

### Manage multiple repositories

Each GitHub connection represents an App installation or one repository’s PAT. Repositories have individual queues, settings and device access.

1. **Add an App for each account or team.** In **GitHub Connections**, use **Connect with GitHub** or **Connect Existing GitHub App…**. Each connection covers one installation and requires no PAT. Click **Verify Connection** to check access. Pausing a GitHub connection stops new jobs for all its repositories. Disconnecting it removes those repositories locally after running jobs and cleanup finish. Device pairings and permissions on GitHub stay in place.
2. **Choose repositories.** On Mac, open **Repositories → Add Repositories…** and select the GitHub connection. In the browser, expand **Add repositories** under the App name and click **List authorized private repositories**. Choose the trusted private repositories to enable and their Runner Pool. Coordinator checks the whole selection before adding it. If a repository is missing, review the App installation with its owner on GitHub and refresh the list.
3. **Manage one repository.** **Switch** changes the shared selection for settings, queue, job history, smoke tests and CLI commands. Other repositories continue to run. Use **Pause**, **Resume** or **Disconnect…** beside a repository to affect that repository only.

### Assign Runner Pools

In **Runner Pools**, create a pool, select paired devices and save it. Assign it to the intended repositories. In the browser, choose a pool beside each repository under **Repositories** and click **Apply pool**. Multiple repositories can share a pool and one device may belong to several pools. For example, assigning a pool containing only the two design Macs to `acme/web` keeps that repository's jobs on those Macs.

- **No devices** prevents new jobs from starting. An empty named pool has the same effect. **All devices** includes future pairings.
- Membership changes affect new assignments, including retries. Current jobs finish and clean up. Reassign repositories before deleting a pool. Removing a device from a pool preserves the pairing.
- Keep using `runs-on: sparemill`. Pool membership is managed by Coordinator. Every eligible device still needs a matching architecture and enough available CPU and memory.

### Connect with a GitHub App

Open **GitHub Connections**. You can choose repositories on GitHub without entering their addresses. Sign in to GitHub as someone who can create and install a private App for the intended owner. Coordinator receives the App ID and private key directly. If you already have a PEM file, [connect the existing App](#use-an-existing-github-app).

1. On Mac, click **Connect with GitHub**. Choose **Personal account** to use the account signed in to your browser, or choose **Organization** and enter just the organization name, such as `acme` for `github.com/acme`. Optionally grant **Contents** read access for workflow previews. Request **Variables** read and write only for [repository variable fallback](#optional-github-hosted-fallback). Click **Continue to GitHub**. In the browser panel, choose the owner first, then click **Connect with GitHub**.
2. GitHub opens with the App name filled in. Confirm access if GitHub asks. Check the owner and permissions, then click **Create GitHub App** for that owner. **Administration** read/write lets Coordinator register temporary runners. **Actions** read/write lets it check the queue, start smoke tests and request retries. **Metadata** is read-only.
3. Choose **Only select repositories**, select the trusted private repositories you want to authorize, then click **Install**.
4. Return to Coordinator. When verification finishes, the list of eligible private repositories opens. Select the repositories to enable, choose a Runner Pool and confirm. Authorization alone leaves every repository inactive. If you closed GitHub early, use **Continue Installation**. If you closed the list, use [Add Repositories](#manage-multiple-repositories) next to the connection.

**Browser access.** Coordinator polls GitHub, so the team needs no public callback port. Use a browser on the Coordinator host for the redirect to `127.0.0.1:8786`. On a headless host, forward that loopback port over SSH to the same port on the administrator’s computer and open the private session URL there.

### Use an existing GitHub App

If your team already installed an App, you can connect it without a PAT, a browser login or another App registration. The selected installation needs access to at least one active private repository. It requires **Actions** and **Administration** read/write permissions. **Contents** read access enables workflow previews.

> [!IMPORTANT]
> Use a dedicated App with only the permissions listed above. Its private key can authorize **all installations of the App**. Use it only on a trusted Coordinator. Keep its contents out of chat, command arguments and logs.

Have the App owner [generate a private key](https://docs.github.com/en/apps/creating-github-apps/authenticating-with-a-github-app/managing-private-keys-for-github-apps) and deliver it through your organization's secret manager. Installing the App on a repository alone does not let someone generate a key. The original PEM file stays where you selected it. After import, Coordinator requests a separate token for each selected repository, with CI permissions and at most read access to Contents.

1. In **GitHub Connections**, choose **Connect Existing GitHub App…**. Enter the numeric **App ID** or the **Client ID** from the App’s settings.
2. Choose the private key file (UTF-8 PEM, up to 32 KiB) and click **Check Installations**. Coordinator checks the App and lists installations without saving the key.
3. Confirm the App and select the intended owner. Suspended installations cannot connect. Choose **Connect**. To enable another installation, add a separate connection.
4. [Add private repositories](#manage-multiple-repositories) and [assign a Runner Pool](#assign-runner-pools). Importing an installation leaves its repositories inactive until you select them.

For the CLI, [set the `coord` path](#find-the-cli-and-skills) and supply the PEM through standard input. Replace the sample IDs and path with your own. Check the returned owner before importing. You may omit `--installation-id` only for an App with one installation.

```sh
"$coord" github inspect --identifier 123456 --pem-stdin --json < "$HOME/private/team-app.pem"
"$coord" github import --identifier 123456 --installation-id 789012 --pem-stdin < "$HOME/private/team-app.pem"
"$coord" status --json
```

### Store or replace an App key

**GitHub Connections** shows how each key is stored. In `status --json`, see `github_connections[].key_storage` and `keychain_available`. Coordinator renews installation tokens. Employee Runners receive only single-job registrations.

- **Mac** stores newly created and imported keys in macOS Keychain. If Keychain is unavailable, saving stops. Keep the same account and data directory. When the connection is idle, move a legacy file with **Move to Keychain…** or run `"$coord" github secure-key --id GITHUB_ID`. Upgrading leaves existing files in place until you choose to move them.
- **Linux** stores keys under `github-app-keys/` in the Coordinator data directory, with directory mode `0700` and file mode `0600`. Protect the host account and disk.
- **Key rotation** affects one local connection. Wait for running jobs to finish. If a revoked key is blocking cleanup during disconnection, you can still replace it to complete cleanup. Select **Replace Private Key…** or run `"$coord" github replace-key --id GITHUB_ID --pem-stdin < "$HOME/private/new-key.pem"`. Use the connection ID from `github_connections[].id`. Verify the connection after replacing its key. Other connections may still use the old key. Revocation on GitHub is a separate administrator action.

### Connect with a PAT

On Mac, choose **GitHub Connections → Add Personal Access Token…**, enter one private repository and use **Create token on GitHub**. Paste the token, select a Runner Pool and click **Verify and Connect**. Each PAT belongs to one repository.

1. In the browser, follow **Connect with a personal access token** for the first repository. Expand **Personal access token (PAT)** in the repository settings. Choose the link for daily jobs only (**Actions** read) or for jobs, smoke tests and automatic retries (**Actions** read/write). Both links prefill the owner and **Administration** read/write for registering temporary runners.
2. On GitHub, confirm **Resource owner**, choose **Only select repositories** and select just the private repository you entered. Check the expiration and click **Generate token**. If GitHub shows **Pending**, ask your organization administrator for approval.
3. Paste the PAT into **GitHub token** in Coordinator and click **Verify and Save**. Saving checks read access. Registration and workflow dispatch exercise their respective write permissions.

### Switch between saved credentials

Wait for active jobs to finish. In repository settings, select **Authentication → GitHub App** or **Personal access token (PAT)** and verify and save. Coordinator keeps the saved PAT when you connect an App. If the App loses access, Coordinator never switches back to the PAT automatically.

In the CLI, add `--auth app` or `--auth pat` to your usual `configure` command. Check `auth_mode` in `status --json`.

### Move an existing job onto SpareMill

On Mac, open **Repositories → Review repository workflows…**. In the browser panel, choose **Connect your CI**. Select a workflow and expand a job. Copy the suggested `runs-on` line and open the exact line in GitHub. Ordinary jobs use `sparemill`. For a job with an explicit ARM runner or a recognized native architecture check, the preview suggests keeping that architecture. Review native dependencies when the repository default differs from the original host. By default the suggested line keeps pull requests and other branches on the original runner. With trusted branches enabled, review the additional events in the suggested condition. The assistant flags explicit dependencies on Docker, sudo or Xcode and leaves dynamic or unsupported configurations for manual review.

Workflow listing uses Actions read access. For automatic file previews, grant Contents read access during GitHub App or PAT setup. You can also paste the YAML into the local panel. The administrator reviews and commits the edit on GitHub. [GitHub contents permissions](https://docs.github.com/en/rest/repos/contents#get-repository-content)

Each waiting job has an action next to its reason. Open the affected workflow, see devices of the requested architecture, or create invitations with a hint to recruit that architecture.

### Optional GitHub-hosted fallback

Keep `runs-on: sparemill` to run only on team devices. Existing architecture, VM size and `local-ci-*` labels keep working. To let an ordinary job use GitHub-hosted Linux when the pool has no capacity, opt in once per repository and job.

#### Smart Fallback

Use this for tests that can run on both the repository’s default VM and `ubuntu-latest`. A small GitHub-hosted job waits up to 120 seconds for an online, idle local runner. If Coordinator is offline, the PR is ineligible or the wait expires, GitHub runs the tests on `ubuntu-latest`. Both the routing job and hosted tests can consume paid minutes. No `SPAREMILL_HOSTED` variable is needed.

1. Give Coordinator’s GitHub App or fine-grained PAT **Contents** read and [**Commit statuses** read and write](https://docs.github.com/en/rest/commits/statuses) on the private repository. Approve updated installation permissions for an existing App. Only enable this where you trust everyone who can write commit statuses. The routing status signals readiness only. Keep the actual tests as required checks.
2. Open **Repositories → Smart Fallback**, enable it, then **Verify and Save**. To run PRs locally, review [trusted branches and pull requests](#trusted-branches-and-pull-requests). To send every PR directly to GitHub, set `with: { allow-pr: false }` on `route`. When local PRs are disabled, the generated example already includes this setting. Copy it again after changing the policy.
3. Copy the example from Coordinator. Merge `route` into your existing `jobs`, add it to the test’s `needs` and replace its `runs-on`. Keep the original job ID, permissions, conditions and steps. Give `route` the same upstream dependencies so it runs just before the test.

```yaml
jobs:
  route:
    permissions:
      actions: read
      statuses: read
    uses: rx1223/sparemill/.github/workflows/route.yml@a071bd27a8da936687f973283ee004f6830c25c0
  test:
    needs: route
    runs-on: ${{ needs.route.result == 'success' && needs.route.outputs.attempt == github.run_attempt && needs.route.outputs.runner || 'ubuntu-latest' }}
    # Keep the existing steps here.
```

For **eight parallel shards**, add `with: { slots: 8 }` to `route`, retain the matrix and use this line for the test job.

```yaml
runs-on: ${{ needs.route.result == 'success' && needs.route.outputs.attempt == github.run_attempt && fromJSON(needs.route.outputs.runners || '[]')[strategy.job-index] || 'ubuntu-latest' }}
```

- Use one route per job or parallel matrix. Set a distinct `key` for each route (1–16 lowercase letters or digits). Set `slots` to the matrix size (1–16) and tune `wait-seconds` (10–300).
- **Short windows (10–14 seconds).** For eight shards and a warm pool, try `with: { slots: 8, wait-seconds: 11 }`. The 11 seconds start when the route job starts and include up to 1.8 seconds to collect more ready runners. GitHub queuing and teardown take additional time. Cold starts may send every shard to Hosted. The job name still shows the 15-second minimum reservation accepted by older Coordinators.
- **Upgrading an existing workflow?** Replace both `uses` and `runs-on` as shown above. Remove any `hosted-only` rule based on `github.run_attempt` if you want new local runners on a full rerun. Keep intentional hosted-only policies. Updating the apps leaves workflows unchanged.
- For windows of 15 seconds or longer, the route waits up to 10 seconds after the first runner is ready for more runners within the original `wait-seconds` limit. A single job starts immediately, as does a matrix with all slots ready. Each ready runner takes one shard. GitHub hosts the rest. Before the first runner is confirmed, the route retries temporary GitHub read failures up to twice.
- **Re-run all jobs** requests fresh runners with new one-time labels. Coordinator checks write access for both the original actor and the person starting the rerun. Coordinator v0.20.0 and earlier can still serve the first attempt. On a full rerun they leave the new request unanswered, so GitHub takes over after the wait. Rerunning only a shard without its route uses `ubuntu-latest` immediately.
- The decision happens **before** GitHub queues the test. A late VM cannot start a second copy. A runner lost after handoff cannot be replaced by this route. Avoid approval gates, concurrency delays or `max-parallel` limits after routing because idle runners expire.
- To return to local-only CI, remove `route` and its dependency, then restore `runs-on: sparemill`. Disabling only the Coordinator switch leaves routed workflows using GitHub.

#### Repository variable fallback

1. Grant the GitHub App installation or fine-grained PAT [Variables read and write](https://docs.github.com/en/rest/actions/variables) for the repository. New App registrations can request this permission separately. It lets the credential change other Actions variables too.
2. In **Repositories**, select a default architecture or let a compatible device supply it. Set the default VM size within [GitHub's private Linux runner limits](https://docs.github.com/en/actions/reference/runners/github-hosted-runners) of 2 vCPUs and 8 GB. Enable **GitHub-hosted fallback** and click **Verify and Save**. Coordinator creates the repository Actions variable `SPAREMILL_HOSTED` if missing, sets it to `local` initially and manages it automatically. Use one Coordinator per repository.
3. The workflow only reads the variable. Copy the suggested line from the workflow review and preserve existing event and branch checks. Use the examples below only for jobs already restricted to trusted events.

**You don’t need to create the variable.** View it in the GitHub repository under **Settings → Secrets and variables → Actions → Variables**. Never put a token there. Coordinator leaves an unrecognized value untouched and reports a conflict.

If you already use `ubuntu-latest` and have **Auto Architecture** enabled, this shorter line keeps `ubuntu-latest` for hosted runs. The `x64` signal selects GitHub’s hosted runner. Either architecture can run locally.

```yaml
runs-on: ${{ vars.SPAREMILL_HOSTED == 'x64' && 'ubuntu-latest' || 'sparemill' }}
```

For repositories that also need the ARM64 hosted option, use the full expression.

```yaml
runs-on: ${{ vars.SPAREMILL_HOSTED == 'arm64' && 'ubuntu-24.04-arm' || vars.SPAREMILL_HOSTED == 'x64' && 'ubuntu-24.04' || 'sparemill' }}
```

Coordinator samples the selected pool every 15 seconds. After two checks without an available, compatible device, Coordinator selects hosted Ubuntu for the configured architecture. With Auto Architecture, it checks both local architectures before selecting hosted x64. Capacity returning switches the next check to local. This signal cannot reserve capacity. GitHub [selects runners by label](https://docs.github.com/en/actions/how-tos/write-workflows/choose-where-workflows-run/choose-the-runner-for-a-job) for new runs. Queued and running jobs keep their original selection. To move a waiting run, check the destination, cancel it and trigger a fresh run.

> [!WARNING]
> Hosted minutes can cost money. Disable fallback and save before revoking access. If Coordinator crashes or loses connectivity, GitHub keeps the last value. Stop the writer and set `SPAREMILL_HOSTED` to `local` in **Settings → Secrets and variables → Actions → Variables**, or restore the literal label. Check the last synced destination before resuming.

### Caches and job insights

- **Build cache** offers snippets for npm, pnpm, pip, Go and Docker BuildKit. Copy one after checkout with `persist-credentials: false`, replacing the corresponding install or build steps. Adjust versions and paths. Set `packageManager` in `package.json` for pnpm. The templates save only on default-branch pushes. PRs may read [GitHub Actions caches](https://docs.github.com/en/actions/reference/workflows-and-actions/dependency-caching). Keep credentials, sensitive dependencies and private files out. Storage limits and charges can apply.
- **Docker** is optional per repository. Upgrade the Runners first. Each new VM prepares rootless Docker and Buildx, adding startup time. Start with 2 vCPUs and 4 GiB. Exclude `.git` and secrets in `.dockerignore`. The [BuildKit cache](https://docs.docker.com/build/cache/backends/gha/) example loads the image locally without pushing it. No shared host daemon or cache directory is needed.
- **Job history** estimates the [standard hosted Linux price](https://docs.github.com/en/billing/reference/actions-runner-pricing) for the last 30 days of verified local execution, rounding up each job to whole minutes. The history holds up to 1,024 jobs. Actual savings depend on included minutes, runtime differences, local costs and cloud use. After three successful samples for the same workflow, job name and architecture, the panel estimates remaining time from the median. Compare the longest median wait, VM preparation and runtime separately. Waiting can overlap setup. A pass on retry alone cannot identify the cause.

The CLI exposes these features through `cache --json`, `jobs --json`, `configure --hosted-fallback=true --docker=true` and `reserve --max-runners 2`. Include your usual repository and resource arguments. The two switches are independent and off by default.

### Compare the pool with GitHub Hosted (v0.25.0)

In Coordinator, select a repository and open **Dashboard → Cost and performance**. The browser panel shows the same comparison in **Job history**. The CLI includes it under `dashboard` in `jobs --json`.

- **Capacity and activity.** Check today's completions, online devices, current VM allocations and available offers. Shared limits appear when all online devices report them. Local share counts completed jobs in the same workflow and job family, including sibling shards. It excludes route jobs and counts carried-forward results once.
- **Cost.** Compare the last 30 days or just runs with a recognized SpareMill route. Each successful local job replaces the median estimated price of a successful standard Ubuntu job with the same workflow name, job name and shard. GitHub rounds each job up to whole minutes. The estimate deducts observed route costs once. The separate hosted total includes fallbacks and reruns. Allowances, discounts, electricity and hardware costs can change the actual savings.
- **Speed.** Inspect P50 and P95, sample counts and the comparison weighted by the local mix of jobs. Job times exclude earlier route jobs. Creation to start can overlap VM preparation. Preparation and deletion require local receipts. Missing timings remain blank.
- **Health.** Follow alerts for offline devices, disk pressure, permissions and missing deletion receipts. Runner checks again after connectivity returns. It retries eligible cleanup up to three times while idle, checking ownership under the host lock. It leaves uncertain or executing VMs alone. Reconnect revoked accounts manually.

Hosted history uses the existing Actions read permission. Backfill runs in batches for workflows with verified local executions. Coverage is limited to 1,024 verified local jobs and 4,096 hosted samples per repository, with up to 1,000 completed runs and 1,000 jobs per run scanned. A partial history can change the estimate. Hosted samples never authorize a local retry.

### Retry a job when a Runner goes offline

Automatic retry is off by default. On Mac, open **Repositories**, switch to the intended repository, select **Retry once on another device after a runner disconnects**, then **Verify and Save**. In the browser panel, the retry option is in the repository settings. The token needs **Actions: read and write** as well as **Administration: read and write**. If you used the scheduling-only token, update its Actions permission before enabling retries. In the CLI, add `--auto-retry-runner-loss=true` or `--auto-retry-runner-loss=false` to your usual `configure` command. Omitting the flag keeps the saved value.

If a device disappears during a job's first attempt, Coordinator checks the device reports and GitHub's job result. After GitHub marks the original workflow complete, Coordinator requests one rerun if the job failed because its Runner was lost and another compatible device is available. The job starts at the first step in a fresh VM. With Auto Architecture, an unpinned job can retry on a different architecture. Coordinator waits up to 24 hours from the detected loss for the original run to finish and a compatible device to become available. After that, an administrator can rerun the job manually. Code or test failures, cancellations and ambiguous failures keep their original result. **Job history** and `jobs --json` show the retry decision. Reserve `sparemill`, `sparemill-*` and `local-ci-*` for SpareMill devices because GitHub can assign work to any runner with matching labels.

Enable this setting only for workflows that are safe to repeat. For example, if a job publishes a package before its device loses power, its next attempt repeats the publish step. GitHub also reruns jobs that depend on the interrupted job. [GitHub job rerun behavior](https://docs.github.com/en/rest/actions/workflow-runs#re-run-a-job-from-a-workflow-run)

## Run the first job

1. On Mac, open **Overview → Check Workflow…**. In the browser panel, click **Check smoke workflow**. Check whether your private repository has the [workflow template](.github/workflows/smoke.yml) on its default branch. If missing, open the prefilled GitHub editor, review the path and YAML, then commit the file or merge a pull request. If the editor opens empty, copy or download the template from the panel. Enable a disabled workflow in GitHub, then choose **Check again**.
2. With sharing on, click **Run Test** on Mac or **Run smoke test** in the browser panel. Coordinator chooses an available architecture and dispatches a real job. You can explicitly select ARM64 or x64 to observe the queue while a device is unavailable. On Mac, track progress in **Overview** while the test runs.
3. Check the test results. **Passed end to end** requires a successful GitHub run and job plus the matching device’s receipts for accepting the lease, creating the VM and deleting it. Follow the GitHub link for logs or to cancel a queued test. Failed and cancelled jobs keep their results and links. A reconnecting device can resend its deletion receipt.

For ordinary Linux jobs on the repository’s default branch, use one line.

```yaml
runs-on: sparemill
```

### Choose which devices can run a job

In Coordinator, open **Repositories → Job defaults → Architecture**, choose **Auto Architecture**, then **Verify and Save**. With Auto enabled, any eligible ARM64 or x64 device in the repository’s pool can run `sparemill`. A size-only label such as `sparemill-4cpu-8gib` works the same way. An explicit architecture always takes priority, even if the job has to wait.

Use Auto when your tools, Actions and container images support both architectures. Include `${{ runner.arch }}` in cache keys for native binaries. Existing repositories keep their settings. The default recommendation still selects and remembers one architecture.

For the CLI, add `--default-arch auto`, `--default-arch arm64` or `--default-arch x64` to your usual `configure` command. Check `default_arch` with `status --json`. Auto Architecture requires Coordinator v0.17.0 or later.

| Job needs | `runs-on` |
| --- | --- |
| Repository defaults | `sparemill` |
| Native Intel/AMD or ARM64 tools | `sparemill-x64` or `sparemill-arm64` |
| 4 vCPUs and 8 GiB using the repository’s architecture setting | `sparemill-4cpu-8gib` |
| 4 vCPUs and 8 GiB on ARM64 | `sparemill-arm64-4cpu-8gib` |

By default the VM size comes from the repository settings unless the label includes a size. One device must have the requested CPU and memory after the employee’s reservations. The job waits until a matching device has enough capacity. The original `local-ci-arm64` and `local-ci-x64` labels still select their respective architectures. By default, only same-repository `push` and `workflow_dispatch` events on the default branch can request a VM.

### Smart Scheduling

In Coordinator v0.23.0 or later, open **Repositories → Job defaults → Smart Scheduling**, then **Verify and Save**. This is optional for each repository. Keep using `runs-on: sparemill` or your existing [Smart Fallback](#smart-fallback) route. Scheduling alone does not enable GitHub Hosted.

Before connecting your first repository, you can turn on **Repositories → First repository → Smart Scheduling** or run `"$coord" configure --smart-scheduling=true`. That preference applies only to the first repository you connect, even if you select several at once.

Runner reports how much CPU and memory it can offer now, including any reductions from [Smart Sharing](#smart-sharing). Coordinator plans new VMs across eligible devices, accounts for parallel slots and reserves 512 MiB per VM for virtualization. It favors jobs with fewer matching devices. A small queue can use more per job. A busy queue shares the available resources. Running VMs keep their size.

- The repository defaults are the minimums. For jobs that can tolerate fewer CPUs, lower **Minimum vCPUs per VM**. Memory never goes below the configured amount. A size label such as `sparemill-4cpu-8gib` is always exact.
- Automatic increases stop at 3× the default vCPUs or 8 vCPUs, whichever comes first. Boosted VMs can get up to 2 GiB per vCPU, capped at 12 GiB. Higher configured defaults are preserved. Extra CPUs may have little effect on serial work.
- With two devices offering 6 vCPUs, 32 GiB and four slots each, two jobs can each get 6 vCPUs and 12 GiB. With eight jobs and a minimum of 2 vCPUs, six fit. Allowing 1 vCPU can fit all eight at 2, 2, 1 and 1 vCPU per device. These are simulated allocations. Hosted usage also depends on VMs becoming ready before the route closes.

For the CLI, add `--smart-scheduling=true` to `configure`. Use `--scheduling-min-cpus 1` only if appropriate for all unsized jobs in the repository. Set it to `0` to follow the repository CPU default. Run `go test -v ./internal/coordinator -run TestSmartSchedulingSimulation` to repeat the two-device simulation.

### Trusted branches and pull requests

For a private repository where every writer is trusted to run code before review, enable **Include trusted branches and pull requests from this repository** in its Coordinator settings. The switch starts off and is independent for each repository. With the CLI, add `--trusted-branches=true` to the existing `configure` command, keeping the repository and VM size. Verify `trusted_branches` with `status --json`. Use `false` to return to the default policy.

- A `pull_request` must originate in the connected repository and target its default branch. The PR head repository, branch and commit must match the run. Forks and `pull_request_target` cannot request capacity.
- For pushes and manual runs on other branches, Coordinator verifies the current branch tip. These checks require Contents read access. An older commit or a deleted branch will not start a VM.
- For both additions Coordinator checks the original human actor’s [effective write access](https://docs.github.com/en/rest/collaborators/collaborators#get-repository-permissions-for-a-user). Missing or inconsistent evidence blocks new capacity. Open the queue for details.

Set the workflow condition too. Keep external PRs, bot jobs and unsupported events on a hosted runner. Review the suggested line before applying it. When Coordinator sees an ineligible job queued for the same pool, it pauses new registrations for that pool. GitHub selects a matching job after registration, so these capacity checks alone cannot isolate untrusted workflows. A queued job does not automatically switch to GitHub-hosted infrastructure if a device goes offline.

Jobs run as the unprivileged `ci` user in a minimal Ubuntu guest with Git and curl. For image builds, enable rootless Docker in the repository settings. Keep jobs requiring sudo, privileged containers, Xcode or the full GitHub-hosted toolset on runners that support them.

<a id="inspect-the-queue-and-run-a-smoke-test"></a>

<details>
<summary>Queue diagnostics and job history</summary>

Once a repository is configured, Coordinator displays queued GitHub jobs with their workflow, job name, link, requested labels, creation time and reasons the pool may be unable to start them. For example, if an x64 build needs 4096 MiB and the only sharing x64 device has 2048 MiB available, the panel shows the shortfall. It shows both the GitHub sample time and each device's last report. Coordinator samples GitHub roughly every 45 seconds. It marks a device's status unknown after 45 seconds without a report. Branch and event filters determine which jobs can trigger a new VM. When a device is preparing a runner, GitHub still decides which matching job it will receive.

Open **Job history** to inspect ordinary jobs executed by the pool or export them to CSV. Each row matches GitHub’s runner identity to the device and includes a job link, architecture, result, time from creation to start, VM preparation time, execution time and VM deletion receipt. Creation-to-start can include dependency and approval waits. VM preparation spans lease acceptance to the point the device is ready to start the runner. Missing timestamps stay blank and deletion stays unconfirmed until a receipt arrives. Each repository retains up to 1,024 verified jobs. A rerun of an older workflow that escaped queue sampling can remain missing. The panel shows how many device leases still lack a match.

Coordinator keeps the latest smoke test per repository and the most recent 1,024 lease observations across the Coordinator. The status panel listens only on the local management port.

</details>

## Connect devices without a public IP address

```mermaid
flowchart LR
    subgraph device["Employee computer"]
        runner["Runner"] -->|Creates and deletes| vm["One-job Ubuntu VM"]
    end
    runner -->|Requests work over the company network or VPN| coord["Coordinator"]
    coord -->|Checks the queue| gh["GitHub Actions"]
    vm -->|Picks up one job| gh
```

<details>
<summary>Network and scheduling details</summary>

Employees can share behind NAT without exposing an inbound port. Coordinator polls GitHub, so it needs no incoming webhook. Tailscale first tries a direct connection and can relay traffic when network conditions require it. The VM uses ordinary outbound access for GitHub and software repositories. Tailnet credentials stay on the host. Teams with an existing corporate VPN can put the same device API behind an internal HTTPS reverse proxy. Remote device connections require HTTPS. For a test on a single host, use `http://127.0.0.1:8787`. [Tailscale connection types](https://tailscale.com/docs/reference/connection-types)

Coordinator polls GitHub for `queued` and `in_progress` workflow runs and their queued jobs. It accounts for existing leases by job label, so ARM64 and x64 devices share one count of unclaimed Auto jobs. When a device claims a lease, Coordinator issues a single-use JIT configuration. GitHub assigns a job with matching labels when the runner comes online. Each VM has its own lease, recovery journal and deletion receipt. Persisted leases and VM ownership markers let Runner reconcile and clean up after a crash. The first template build and jobs that install tools from scratch take longer to start. If a pool has no available devices, jobs stay in GitHub's queue. Rerunning a job with the same runner label sends it back to the same queue. To use a GitHub-hosted runner, cancel the waiting run and dispatch a workflow configured with a hosted runner label, or select that label through an existing workflow input. [GitHub routing and ephemeral runners](https://docs.github.com/en/actions/reference/runners/self-hosted-runners)

</details>

## Pilot scope

- **Connect trusted private repositories.** The trust boundary includes repository members, anyone who can trigger builds, third-party actions, dependencies and employee hosts. Branch and event filters govern capacity provisioning. GitHub can still assign any eligible job with matching labels to an online runner. Limit who can edit and trigger workflows. Keep external pull requests, release signing, production deployments and highly sensitive data on dedicated infrastructure.
- **Verify network isolation.** Runner creates guests without host directory mounts. The guest account has limited privileges and its outbound traffic to common private networks is restricted. Have IT test the pilot subnet for access to corporate address ranges, globally routable IPv6, DNS, proxies and host NAT. Apply host firewall rules or network segmentation according to company policy.
- **If a device goes offline.** A job still in GitHub’s queue can run on another eligible device in the repository’s pool with a compatible architecture and enough capacity. For a job interrupted during execution, the Coordinator applies the retry setting above. To retry a failed job manually, open the run in Actions. Pausing sharing lets the current job finish. After a power loss, a VM disk can remain until the same employee account restarts Runner and it can verify ownership and clean up. GitHub Actions retains job logs. This release provides no central archive of guest diagnostic logs.
- **Measure savings against actual bills.** Subtract electricity, reruns, maintenance and fallback costs from the reduction in cloud charges. Also track foreground application latency and whether employees want to keep sharing. The job history estimate is useful for comparison. Check the billing statement for actual spend. [Pilot metrics and alternatives](docs/plan.en.md)

## Use a local AI assistant

Run the assistant under the same operating system account as the app. An administrator can ask, “List the queued jobs, with links and the reason each is waiting.” An employee can ask, “Pair this computer with the company Coordinator, reserve 4 logical CPUs and 8 GiB of memory for me, and leave sharing paused.” If the role's skill is installed, invoke `$sparemill-admin` or `$sparemill-runner`. Enter GitHub tokens and one-time pairing codes yourself in the local panel. The chat only needs the repository, address, device name and resource limits. [Copyable prompts](internal/guides/prompts.en.md)

<details>
<summary>CLI paths, skills and commands</summary>

### Find the CLI and skills

Each role's release package contains its CLI. The examples use shell variables for the two paths. Set the variable for the app installed on this machine. On macOS, these examples assume the apps are in Applications. Adjust the path if you installed an app elsewhere.

```sh
coord="/Applications/SpareMill Coordinator.app/Contents/MacOS/sparemill-coordinator"
runner="/Applications/SpareMill Runner.app/Contents/MacOS/sparemill-runner"
```

On Linux, start in the parent directory of the extracted packages. These paths are for x64. On ARM64, replace `x64` with `arm64`.

```sh
coord="./sparemill-coordinator-linux-x64/sparemill-coordinator"
runner="./sparemill-runner-linux-x64/sparemill-runner"
```

Each app bundles English and Chinese prompts and skills for its role. The commands below use the app’s saved language to print the prompts, show the administrator skill and install it in your assistant’s skills directory. Employees can substitute `"$runner"` for `"$coord"`. If you reinstall a skill after editing it locally, the installer preserves your edits and reports the conflict. [English prompts and role guides](internal/guides/prompts.en.md)

```sh
"$coord" skills prompts
"$coord" skills show
"$coord" skills install --dir "$HOME/.agents/skills"
```

### Common commands

The panel and CLI share the app instance for the same account and data directory. Commands start the local background process when needed. Checking status and initial CLI pairing leave sharing off on a new installation. Append `--json` to a command for machine-readable output.

| Task | Command on the machine with that role |
| --- | --- |
| Check a GitHub connection | `"$coord" github verify --id GITHUB_ID --json` |
| List authorized repositories | `"$coord" connection available --id GITHUB_ID --json` |
| Add repositories without enabling devices yet | `"$coord" connection add --from GITHUB_ID --repo acme/web --repo acme/api --pool none` |
| Create a pool of paired devices | `"$coord" pool create --name Design --device DEVICE_ID --device SECOND_ID` |
| Assign a pool to a repository | `"$coord" pool assign --repo acme/web --pool POOL_ID` |
| Select a repository for queue, history and tests | `"$coord" connection switch --id acme/web` |
| Pause or resume one team | `"$runner" connection pause --id TEAM_ID` · `"$runner" connection resume --id TEAM_ID` |
| Check configuration, queue reasons and devices | `"$coord" status --json` · `"$coord" queue --json` · `"$coord" devices --json` |
| View job history or export CSV | `"$coord" jobs --json` · `"$coord" jobs --csv > sparemill-jobs.csv` |
| Create five independent invitations in a private terminal | `"$coord" invite --count 5` |
| Inspect invitations without revealing codes | `"$coord" invites --json` |
| Set weekday overnight sharing after 15 minutes idle | `"$runner" reserve --cpu 4 --memory 8GiB --idle-only=true --schedule weekdays@18:00-08:00` |
| Pause for one hour or until 09:00 tomorrow | `"$runner" pause --for 1h` or `"$runner" pause --until tomorrow` |
| Generate a pairing code in a private admin terminal | `"$coord" invite` |
| Revoke a device | `"$coord" revoke --id DEVICE_ID` |
| Dispatch a real smoke test and wait up to 15 minutes | `"$coord" smoke run --arch auto --wait --timeout 15m --json` |
| Check the latest test and its VM deletion receipt | `"$coord" smoke status --json` |
| Check device status and reserve resources for yourself | `"$runner" status --json` · `"$runner" reserve --cpu 4 --memory 8GiB` |
| Set reservations and enable external-power-only mode for new jobs | `"$runner" reserve --cpu 4 --memory 8GiB --only-on-ac=true` |
| Generate a diagnostic report for IT | `"$runner" diagnostics --json` |
| Start sharing | `"$runner" start` |
| Pause new jobs and let the current one finish | Run `"$runner" pause`, then check `"$runner" status --json` until the state is `paused`. |

**GitHub connections and Runner Pools.** Use `status --json` for `github_connections[].id`, `connections[].github_id`, `connections[].pool_id` and `pools[].id`. Use `devices --json` for device IDs. `github pause|resume|verify|reauthorize|disconnect --id GITHUB_ID` acts on a GitHub connection. Use `github connect --personal` or `github connect --org acme` for a short-lived setup URL to open privately on the Coordinator host. The earlier `github connect --repo acme/web` form still works. The administrator still approves access on GitHub. For `pool update --id POOL_ID --name Design --device DEVICE_ID`, repeat `--device` for every member to retain or use `--empty` to clear membership. Use `pool delete --id POOL_ID` for an unused pool.

**Repository and team IDs.** Read `connections[].id` in each app’s `status --json`. Coordinator uses `owner/repo`. Runner uses a local team ID. Both accept `connection pause`, `connection resume`, `connection switch` and `connection disconnect` followed by `--id ID`. A row with `draining=true` is waiting for cleanup before removal. Check the selected repository before running `smoke run`.

`state=accepting` means the employee has enabled sharing. The `activity` field reports `connecting`, `waiting_for_capacity` (CPU or memory), `waiting_for_power`, `waiting_for_disk`, `waiting_for_idle`, `waiting_for_schedule`, `waiting_for_connection` (all teams paused) or `waiting_for_job` (polling). The `shareable_cpu` and `shareable_memory_mib` values describe the latest measured capacity only when `capacity_known` is true. For example, a device that reserves all its CPUs can enable sharing and will request work once CPU capacity is available. To check whether a queued job fits a device, compare its latest report time, architecture and capacity from `devices` with the job's labels, wait reason and repository VM size from `queue`. GitHub confirms the final assignment.

When providing a new PAT or pairing code through the CLI, read it from standard input using `--token-stdin` or `--code-stdin`. On macOS, pipe credentials directly from your Keychain. Use the service names you already saved and substitute your repository, HTTPS address and device name. On Linux, use your company's local password manager on the left of the pipe, or enter the credential in the local panel. The `invite` command prints a usable credential. When an assistant logs command output, generate the invite in the admin panel and deliver it privately.

```sh
security find-generic-password -s 'SpareMill GitHub token' -w |
  "$coord" configure --repo acme/build --cpu 2 --memory 3GiB --token-stdin
security find-generic-password -s 'SpareMill pairing code' -w |
  "$runner" pair --url https://ci.example.ts.net --name "Design Mac" --code-stdin
```

**Adding a connection.** For another Runner team, add `--add` to the `pair` command above. Plain `pair` can replace the primary pairing. For another PAT repository, pipe its token to `"$coord" connection add --repo acme/api --token-stdin`.

The app keeps running after the CLI returns. Use `"$coord" service stop` or `"$runner" service stop` to quit. To let an employee's job finish, pause and wait for `paused` before stopping Runner. If a smoke test wait times out, follow the original test using the returned `check_id`, for example with `"$coord" smoke status --check-id CHECK_ID --wait --timeout 15m --json`.

</details>

## Build from source

Use Go 1.23 or later. On Mac, install Xcode Command Line Tools and build Coordinator with cgo enabled (`CGO_ENABLED=1`) for Keychain support. Go downloads the pinned YAML parser for workflow previews. [Third-party notices](docs/third-party-notices.txt)

```sh
go test -race ./...
go vet ./...
mkdir -p dist
go build -o dist/sparemill-coordinator ./cmd/coordinator
go build -o dist/sparemill-runner ./cmd/runner
```

On macOS, run [`scripts/macos/test-native.sh`](scripts/macos/test-native.sh) to check invitation handling, settings conflicts, repository switching and restart decisions. The checks use sample data and leave installed apps alone.

Run `./dist/sparemill-coordinator` and [connect your repository](#set-up-the-coordinator). Follow the smoke test steps above to validate your own device. For the published downloads, see the [v0.25.0 release notes](https://github.com/rx1223/sparemill/releases/tag/v0.25.0).

Both binaries support `--version`, `--no-browser` and `--data-dir`. Use `--no-browser` to start the service without opening a panel. For a headless Coordinator, forward its local management port 8786 over SSH and open the local session URL printed by the app in the administrator's browser. Keep that URL private. State is stored in `~/Library/Application Support/Local CI/` on macOS and `$XDG_CONFIG_HOME/Local CI/` on Linux (default `~/.config/Local CI/`). Only the current account can read and write configuration files. Each device stores its own credential and the administrator's GitHub token stays on Coordinator. Use company-managed accounts and encrypted disks for a production pilot.

On macOS, install Xcode Command Line Tools with the Swift compiler and AppKit SDK, then run `./scripts/package.sh` to build all release packages and their SHA-256 manifest in `dist/`. To build the employee installer, the script downloads and verifies a pinned Canonical package. Set `SPAREMILL_MULTIPASS_PKG` to the absolute path of an existing copy to reuse it. The installation wizard includes the full license text supplied with Multipass. [Canonical release](https://github.com/canonical/multipass/releases/tag/v1.17.2) · [macOS third-party licenses](https://github.com/canonical/multipass/blob/v1.17.2/packaging/macos/LICENCE.html)

Official Mac releases use Sparkle 2.10.1. The publisher builds with `SPAREMILL_SIGN_UPDATES=1` and uploads the two generated appcast XML files beside the final universal ZIPs. Both feeds and archives are signed with the publisher's Ed25519 Keychain identity (`sparemill-release-v1`). Retain that identity for subsequent releases. For a separately distributed build, supply your own public key via `SPAREMILL_UPDATE_PUBLIC_KEY` and matching account via `SPAREMILL_UPDATE_ACCOUNT`. [Sparkle publishing guide](https://sparkle-project.org/documentation/publishing/)

The [Pages workflow](.github/workflows/update-pages.yml) verifies both signed appcasts and both universal ZIPs with the public key before deploying. Each [Runner](https://rx1223.github.io/sparemill/updates/runner.json) or [Coordinator](https://rx1223.github.io/sparemill/updates/coordinator.json) manifest includes the original signed XML and SHA-256 digests. A failed verification keeps the previous deployment live. For a manual refresh, run **Actions → Publish signed Mac updates → Run workflow** on `main`. It always reads the latest stable release. The signing key stays on the release Mac.

To distribute a signed Mac employee installer, set `SPAREMILL_APPLICATION_IDENTITY` to the Developer ID Application identity, `SPAREMILL_INSTALLER_IDENTITY` to the Developer ID Installer identity and `SPAREMILL_NOTARY_PROFILE` to the name of a configured notarytool Keychain profile. Run the same build script. It signs Runner and its installer, waits for Apple to accept notarization, staples and validates the ticket, and checks the installer with Gatekeeper before generating the final checksums.

Existing packaging jobs may continue to use the corresponding `LOCAL_CI_*` variables.

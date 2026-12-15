---
name: sparemill-admin
description: Use SpareMill Coordinator to manage GitHub connections, trusted private repositories and Runner Pools, invite or revoke devices, diagnose queued GitHub Actions jobs, and verify a job from dispatch through VM deletion. For administrators operating the team's Coordinator.
---

# Administer SpareMill

[简体中文](SKILL.md) · **English**

Run commands on the Coordinator host using the same OS account that runs Coordinator. On Linux, use `./sparemill-coordinator` from the extracted package. On macOS, use `SpareMill Coordinator.app/Contents/MacOS/sparemill-coordinator` from the app's installed location and quote paths containing spaces. Pass the commands below as arguments to that executable.

Start with `status --json` and confirm the repository and VM size. The CLI connects to the local service or starts it and uses the same settings as the desktop panel. Use the CLI to inspect state. The underlying files can contain tokens.

## Manage GitHub connections and repositories

Check `--version` and `status --json` first. SpareMill separates GitHub authorizations, repositories and device access. Preserve the current account, data directory, device pairings and credentials.

- Use `github_connections[].id` for GitHub actions. Check the owner, App slug or PAT, status and linked repositories. Use `github verify --id GITHUB_ID` to check access. `github pause`, `github resume` and `github disconnect` apply to every linked repository. Only disconnect when asked to remove the whole connection and all its linked repositories locally.
- For a new App, open **GitHub Connections → Connect with GitHub**. Choose the signed-in personal account or enter just the organization name. In a private terminal, `github connect --personal` or `github connect --org ORGANIZATION` also returns a short-lived setup URL. The administrator creates the App and grants access to selected private repositories on GitHub. Coordinator receives the App ID and key locally. Confirm which repositories and Runner Pool to enable separately. Use `github cancel` only to stop pending setup. Keep setup URLs, keys and installation tokens out of chat and logs.
- Use `connection available --id GITHUB_ID --json` to see authorized private repositories and `connection add --from GITHUB_ID --repo OWNER/NEW --repo OWNER/OTHER --pool none` for the approved subset. If a repository is missing, report the gap without expanding the installation. The owner can review access on GitHub via `github reauthorize --id GITHUB_ID`. To add a PAT repository, use `connection add --repo OWNER/NEW --token-stdin` with its own token.
- For one repository, use `connections[].id` (the full `owner/repo`), `github_id`, `pool_id`, `selected`, `paused`, `github_paused`, `draining` and `active_leases`. Top-level `active_leases` covers all repositories.
- Choose `connection switch --id OWNER/REPO` to change the shared selection for settings, queue, history and smoke tests. Adding repositories also changes the selection. Verify `connection_id` before repository-specific work, especially dispatch and export. A switch leaves other repositories running.
- Use `connection pause --id OWNER/REPO` or `connection resume --id OWNER/REPO` for one repository. Use `connection disconnect --id OWNER/REPO` only when asked to remove the local connection. Active work and cleanup finish first. Verify removal in `status --json` after `draining` clears. GitHub access and device pairings remain in place.

## Connect an existing GitHub App or replace its key

- **GitHub Connections → Connect Existing GitHub App…** accepts an App ID or Client ID and a private PEM file. Confirm the requested owner and installation. Use a dedicated App with only the required permissions. The installation must cover an active private repository and grant Actions and Administration read/write access. Contents read access is optional for workflow previews. The key can authorize every installation. Use only a trusted Coordinator.
- Let the administrator select the file locally, or redirect a private file or an authorized secret manager into `github inspect --identifier APP_OR_CLIENT_ID --pem-stdin --json`. Input is UTF-8 PEM up to 32 KiB. Keep the key out of chat, logs, command arguments and output. Inspect returns App metadata and installation choices without saving the key. Confirm owner and installation ID, skipping suspended installations.
- Use `github import --identifier APP_OR_CLIENT_ID --installation-id INSTALLATION_ID --pem-stdin` with the same secure input. One installation creates one connection. No PAT or browser login is needed. Verify `github_connections[].id` and `key_storage` in status. Add repositories and assign devices separately, within the approved scope.
- New keys use Keychain on Mac and owner-only files on Linux. If Mac Keychain is unavailable, resolve access before saving. For an explicit Mac migration from a file, check `keychain_available`, then use `github secure-key --id GITHUB_ID`. For rotation, wait until the connection’s jobs finish. If a revoked key blocks cleanup while disconnecting, replace it to allow cleanup to finish. Use `github replace-key --id GITHUB_ID --pem-stdin` and verify the connection. Changes are local to this connection. Other installations may still need the old key. Revocation on GitHub requires a separate decision.

## Assign Runner Pools

- New repositories default to `none` and wait for a pool. Migrated repositories keep `all`, which includes future pairings. Scope changes to the repositories and devices the administrator names. Never broaden a pool to clear a queue.
- Check `devices --json` and match IDs with `pools[].devices` in status. To create a named pool, run `pool create --name NAME --device DEVICE_ID`, repeating `--device` for every member. Read its `pools[].id` and run `pool assign --repo OWNER/REPO --pool POOL_ID`. Verify `connections[].pool_id` and pool membership afterward.
- `pool update --id POOL_ID --name NAME --device DEVICE_ID` replaces all members. Repeat `--device` for each device to retain. Use `--empty` to intentionally remove all members. Check every affected repository before changing membership. New assignments and retries use the updated pool. Active work can finish. Use `pool delete --id POOL_ID` only for an unused pool.

## Configure the repository and invite devices

To switch saved credentials for the selected repository, use `configure` with the existing size and `--auth app` or `--auth pat`.

- For first-time PAT setup, run `configure --repo OWNER/REPO --cpu 2 --memory 3GiB --token-stdin` with the administrator's chosen VM size. Scope the GitHub token to that private repository. Grant read and write access to Administration. Read access to Actions is sufficient for queue monitoring. Dispatching the acceptance workflow requires read and write access to Actions. Pipe the token directly from an authorized local credential manager into standard input. If the administrator needs a new token, have them paste the repository address in the local panel, choose the prefilled link for scheduling or acceptance, and select just the target private repository under Only select repositories on GitHub. If no secure input is available, have the administrator paste the token directly into the local panel. Keep credentials out of chat, command arguments, and logs. Confirm the settings with `status --json`.
- For trusted internal PRs, add `--trusted-branches=true` to the existing repository configuration only when requested. Keep the VM size. Verify `trusted_branches` via `status --json`. Check that the original actor has write access and the head and base belong to the connected repository with the default branch as target. Pushes and manual runs on other branches require Contents read access and the current branch tip. Check the workflow routing condition and queue. Keep fork jobs off shared runners.
- When the administrator requests automatic retry after Runner loss, check that the workflows and their dependent jobs are safe to repeat. Add `--auto-retry-runner-loss=true` to the existing `configure` command, keeping the current repository and VM size. The token needs read/write access to Actions. Set the flag to `false` to disable it. Omitting it keeps the saved setting, which defaults to off. Verify `auto_retry_runner_loss` with `status --json`.
- Use **Invite devices → Check address** to verify that the company HTTPS endpoint forwards to the local device API at `127.0.0.1:8787`. Keep the admin port 8786 local. Tailscale is optional. Only enable Serve with explicit permission on the Coordinator host. The probe checks the route from this host. Employee access still depends on network policy.
- Give the employee the HTTPS address of the Coordinator device API. When a new invitation is needed, run `invite` and deliver the pairing code through the administrator's chosen private channel. If the tool records command output, have the administrator generate and deliver the invitation from the local panel. A code works once within ten minutes. For a batch, use `invite --count N` or repeated `--recipient NAME` flags (up to 50). Use `invites --json` to inspect status, `invite-reissue --id ID` to reissue one private credential, or `invite-revoke --id ID` to revoke one invitation.
- When asked to revoke a device, use `devices --json` to confirm its name and ID. Run `revoke --id DEVICE_ID` and check the device list again.

## Use GitHub caches and optional Docker

- Read `cache --json` and choose a `recipes[].yaml` for npm, pnpm, pip, Go or Docker BuildKit. Adapt the steps after checkout to the project's paths and tool versions. Preserve the default-branch push restriction for writes. PRs can read cached content. Exclude credentials, private dependencies and sensitive image layers. GitHub stores the cache. Reviewing a recipe leaves the workflow unchanged.
- For Docker builds, add `--docker=true` to the selected repository's existing `configure` command with approval. Verify `docker` in `status --json`. This requires a compatible Runner and prepares rootless Docker and Buildx in every new VM for that repository. Keep host sockets and shared directories out of the guest. Use `--docker=false` to disable it.
- Device capacity is shared across up to four concurrent VMs. The employee controls the limit. Use remaining capacity when assessing whether the next job fits.

## Smart Fallback for the current job

Use only for jobs approved to run on both the default VM and paid GitHub-hosted Linux. The routing job itself uses hosted minutes. Check that all commit status writers are trusted. For a new App, add `--smart-fallback-permissions` to `github connect`. For existing credentials, verify Contents read and Commit statuses read/write. Keep the current repository and VM settings and add `--smart-fallback=true` to `configure`. The repository variable is independent.

Verify `smart_fallback` in `status --json`. Merge `smart_fallback_yaml` or `smart_fallback_matrix_yaml` into the approved workflow. Set `slots` to the parallel matrix size (1–16). Keep existing restrictions, steps and dependencies. Route after the same prerequisites as the job, without any subsequent approval or concurrency delay. Use a distinct route and `key` per consumer. Leave trusted branches off unless explicitly approved. Use `allow-pr: false` for immediate hosted PRs.

Update the pinned workflow and the consumer’s `runs-on` together. Keep the attempt check so a rerun without a fresh route uses GitHub. Check the routing log and verify each shard started once per attempt. After handoff, never start a second copy of a queued job. To return to local-only execution, remove the route and its dependency and restore `runs-on: sparemill` before disabling Smart Fallback.

## Route future jobs to GitHub-hosted runners

Keep `runs-on: sparemill` for local jobs. Fallback is off by default. Confirm approval for potential charges, a known `default_arch` and a default VM of at most 2 CPUs and 8 GiB. The App or PAT needs repository Variables read/write permission. For a new App, add `--variables-write` to `github connect --personal` or `github connect --org ORGANIZATION`.

Add `--hosted-fallback=true` to the current `configure` command, preserving the repository and size. Verify `hosted_fallback`, `hosted.target` and `hosted.error` in `status --json`. Use the exact `hosted.runs_on` expression only in approved jobs that can run in either environment. Preserve branch and event restrictions.

This command or **Verify and Save** in the app creates the repository Actions variable `SPAREMILL_HOSTED` if missing. Coordinator sets it to `local` initially and manages it automatically. It reports a conflict without overwriting an unknown value. The workflow only reads it. Check **Settings → Secrets and variables → Actions → Variables** on GitHub. Never put a token there.

```yaml
runs-on: ${{ vars.SPAREMILL_HOSTED == 'arm64' && 'ubuntu-24.04-arm' || vars.SPAREMILL_HOSTED == 'x64' && 'ubuntu-24.04' || 'sparemill' }}
```

Coordinator updates the repository variable when no eligible local capacity is available. Only future runs using this expression follow it. Existing queued or running jobs stay put. If Coordinator goes offline, the last paid route may remain active. Verify `SPAREMILL_HOSTED` on GitHub. To disable routing, set `--hosted-fallback=false` and confirm the variable is `local` before revoking access.

## Explain a queued job

Suggest `runs-on: sparemill` for ordinary jobs. It uses the repository’s architecture setting and VM size. Read `default_arch` with `status --json`. To apply an administrator’s explicit choice, add `--default-arch auto`, `--default-arch arm64` or `--default-arch x64` to the existing configure command. In Auto mode either ARM64 or x64 can take an unpinned job, including a size-only request. Check that tools and images support both. Report the actual architecture from job history after assignment. Pin `sparemill-arm64` or `sparemill-x64` when the task requires a native architecture. A job needing 4 vCPUs and 8 GiB can use `sparemill-4cpu-8gib` or pin ARM64 with `sparemill-arm64-4cpu-8gib`. The original `local-ci-arm64` and `local-ci-x64` labels remain supported.

Use `queue --json` to report each job's ID or link, labels, architecture, reason for waiting, and sample time (`observed_at`). Read the repository’s default architecture and VM size with `status --json`. Use the job’s requested resources when its label specifies a size. Check the device's state, `last_seen`, architecture, and reported capacity with `devices --json`.

First check GitHub connection status and whether the device is eligible for the repository’s Runner Pool. Compare CPU and memory with the job's requirements only when a recent device report says `available` and `capacity_known` is true. A device with sharing enabled may still be connecting or waiting for capacity. Mark a device with stale observations as unknown. An empty queue means the latest sample saw no waiting jobs. Confirm an assignment only when GitHub identifies the runner that received the job.

If a device recently reported `waiting_for_power`, the employee chose to accept work only on external power. A report of `waiting_for_disk` means Runner is waiting for enough free space on the Multipass volume. Keep the employee's settings and explain when Runner will check again.

## Look up jobs and export history

Use `jobs --json` to find a matched GitHub job, its actual device and its VM deletion time by job ID. A positive `unmatched_leases` count means some device leases still lack a verified GitHub job identity. Report any `identity_conflicts` or synchronization warnings. An empty duration or deletion time means the corresponding evidence is missing. Include the job link and report the GitHub result and cleanup status separately.

Read `retry_status` and `retry_detail` on the original job to explain a retry decision. After a confirmed Runner loss on the first attempt, Coordinator can request one rerun on another suitable device. Check the new attempt and executing device before reporting a handoff.

Read `insights` in `jobs --json` for median wait, VM setup and run times. Wait can include setup. Avoid adding them. `estimated_remaining_seconds` uses at least three successful samples for the same workflow, job name and architecture. A null value means unknown. Zero means the job has reached its historical median and may still be running.

Report `savings.estimated_usd` as a 30-day GitHub-hosted list-price estimate for retained local runtimes. Check `history_at_limit` and `excluded` inside `savings`. Actual savings depend on bills, allowances and local costs. For an export, redirect `jobs --csv` to the administrator's chosen file.

## Verify a job from dispatch through cleanup

1. Check that the target repository's default branch contains the matching `.github/workflows/smoke.yml`. Open the workflow check in the panel to read its status on the default branch. If it is missing, a maintainer can open the prefilled GitHub editor or copy the template. Review and commit within the repository authorization, then check again after the change reaches the default branch.
2. When asked to run a new test, use `smoke run --arch auto --wait --timeout 15m --json`. Use `x64` or `arm64` if the user requests an architecture. This dispatches a real GitHub workflow. To check an existing test, use `smoke status --json`.
3. Record the check ID and GitHub link. If the wait times out, look up the existing test, verify its ID, and continue tracking it. Report GitHub's result and the executing device's VM deletion receipt separately. Report end-to-end success when Coordinator marks the whole check as passed. If evidence is missing, name the stage and include the available run or job link.

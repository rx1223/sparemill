# SpareMill prompts for your local AI assistant

[简体中文](prompts.md) · **English**

Open the assistant under the same local user account that runs the Coordinator or Runner. Copy the prompt for the task you want and replace any bracketed placeholders. If the corresponding skill is installed, you can start your prompt with `$sparemill-admin` or `$sparemill-runner`.

For the full instructions, see the [administrator skill](sparemill-admin/SKILL.en.md) or the [employee skill](sparemill-runner/SKILL.en.md).

## Set up a Coordinator

> Use sparemill-coordinator from the local release package to connect this Coordinator to my trusted private repository [owner/repo]. Use 2 vCPUs and 3 GiB of memory per test VM. First check the available commands and current configuration with --help and status --json. I’ll enter the token securely on this computer. Once you’ve confirmed the repository and VM size, check the address employees should connect to and how pairing works. If we need a one-time pairing code, I’ll generate it in the local dashboard and send it to the employee. Keep all credentials private and report only the results.

## Connect an existing App

> Check the local Coordinator version and GitHub connections. Help me import the installation of [App ID or Client ID] owned by [owner]. I’ll select the PEM file on this computer. Keep the key out of chat and logs. Check the App and owner before connecting. If an installation is already connected, show its status and leave it unchanged. Verify the resulting connection and key storage. Keep existing keys, repositories, devices and Runner Pools unchanged.

## Add an App and limit device access

> Use the local sparemill-coordinator CLI to check the version, GitHub connections, repositories, pools and paired device IDs. Help me add a GitHub App for [owner/repo] in the local panel. I’ll approve access on GitHub. Connect only [owner/repo] using that App and limit new jobs to [device IDs] in a new pool named [pool name]. Leave other connections, pool memberships, pairings and VM settings unchanged. If the repository is already connected, report its current access and stop before changing anything. Keep credentials and setup links private. Verify the final repository, App and device list.

## Diagnose the queue and verify a test run

> Use sparemill-coordinator on this machine to list the waiting jobs, with a link and the reason each one is waiting. Check whether the GitHub connection is paused. Compare each job’s requirements with the eligible devices’ last reported status, architecture and available capacity. Tell me when a device hasn’t reported enough information. If an acceptance test is already running, follow it through to the result. If we need a new test and a suitable device is available, dispatch one with smoke run. Report GitHub’s job result and the executing device’s confirmation that it deleted the VM.

## Pair an employee’s computer

> Use sparemill-runner from the local release package to connect to the address IT gave me, [HTTPS address], with the device name [device name]. First check --help and status --json for the available commands and current state. I’ll enter the pairing code securely on this computer. Reserve 4 logical CPUs and 8 GiB of memory for my own work. Verify those settings and leave sharing paused.

## Start or pause sharing

> Use sparemill-runner to start sharing this paired computer with my existing resource reservations. Tell me whether sharing is on and how many CPUs and how much memory are currently available to share. If the Runner is connecting, waiting for capacity or waiting for a job, report that state. Name a specific job only after GitHub confirms the assignment.

> Use sparemill-runner to pause new jobs on this computer. Let the current job finish, then tell me when the Runner’s state is paused.

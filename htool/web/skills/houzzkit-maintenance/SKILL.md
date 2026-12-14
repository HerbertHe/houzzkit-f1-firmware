---
name: houzzkit-maintenance
description: Inspect a Houzzkit Force1 using its SSH-backed MCP server and run explicitly permitted maintenance. Use when asked to check device health or service status, start the workbench, or retry the configured SSD mount.
---

# Houzzkit Force1 maintenance

1. Select the MCP server for the device the operator named. Confirm the hostname if there is more than one device. Verify the SSH host key against the fingerprint shown in the workbench before trusting a first connection. Keep the SSH private key on the client.
2. Discover current tools. Begin with `device_health` and `service_status` if granted. Report unavailable tools and permissions separately from device failures. A listening socket can activate its matching service on demand.
3. Invoke `start_workbench` only when the operator requests it or authorizes that maintenance. Check `service_status` afterwards if available.
4. Invoke `retry_ssd_mount` only for the configured SSD when requested. It may resume containers. If the response contains `approval_required`, show the operator the approval reference and direct them to **MCP 维护 → 待确认**. After they confirm, invoke the same tool once with the returned `approval_id`, using the same registered SSH credential. A call without an ID returns `approved` if an existing confirmation is ready. If the approval expired or the binding changed, request a new approval.
5. Report the device, action, and result. If a write response is lost after disconnecting, check the workbench audit and current device status before requesting another action. Accepted writes continue within their existing time limit.

Use only the granted tools on the selected device. Leave disk formatting, firmware installation, data restore, factory reset, network settings and credential changes to the operator in the workbench. Never fall back to shell execution or use another credential to bypass a denial.

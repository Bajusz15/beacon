# Beacon Master Agent

The **Master Agent** provides machine-wide cloud reporting for Beacon. It runs independently of any project and sends heartbeats to BeaconInfra (or a self-hosted API-compatible backend), ensuring your device is always visible in the cloud dashboard.

## Overview

Beacon has two complementary reporting mechanisms:

| Component | Scope | Purpose |
|-----------|-------|---------|
| `beacon start` | Machine-wide | Device heartbeats, machine health |
| `beacon monitor` | Per-project | Project health checks, logs, metrics |

The master agent is ideal when you want:
- A single heartbeat for the entire machine (not tied to any project)
- Device visibility even when no projects are running
- Separation of machine health from project health

## Quick Start

### 1. Initialize identity

`beacon init` does not perform network requests.

**Local-first (no API key yet):**

```bash
beacon init --name my-homelab-server
```

**BeaconInfra API key** (from Settings → API Keys), after local setup:

```bash
beacon cloud login
# or non-interactive:
beacon cloud login --api-key "bci_live_your_api_key" --name my-homelab-server
```

To use your own server, select it explicitly when saving credentials:

```sh
beacon cloud login --server https://beacon.example.com --api-key YOUR_KEY
```

The server URL is saved locally; no custom build is needed. Without `--server`,
Beacon retains the saved selection or uses the hosted trial. HTTPS is required,
except for loopback development. Use `beacon config show` to inspect the selection.
Restart the running agent after changing servers. Obtain a new API key from the
selected server; hosted-trial credentials do not transfer automatically.

Use **`beacon config show`** to print paths, device name, API base, and whether an API key is set.

To stop sending heartbeats and remove the stored key, run **`beacon cloud logout`** (sets `cloud_reporting_enabled: false` and clears `api_key`).

### 2. Start the Master Agent

```bash
# Run in foreground (for testing)
beacon start

# Or use systemd (recommended)
systemctl --user start beacon-master.service
```

### 3. Verify It's Working

Check the systemd service status:

```bash
systemctl --user status beacon-master.service
journalctl --user -u beacon-master.service -f
```

Your device should appear in the BeaconInfra dashboard.

## Configuration

### ~/.beacon/config.yaml

After **`beacon init`** (local) and **`beacon cloud login`** (API key), the file typically looks like:

```yaml
api_key: usr_your_api_key
device_name: my-homelab-server
heartbeat_interval: 30        # seconds
cloud_reporting_enabled: true
device_id: ""                 # populated after first successful heartbeat
```

| Field | Description |
|-------|-------------|
| `api_key` | User API key from BeaconInfra (starts with `usr_`) |
| `device_name` | Human-readable name for this device |
| `heartbeat_interval` | Seconds between heartbeats (default: 30) |
| `cloud_reporting_enabled` | Set to `false` to disable heartbeats |
| `device_id` | Auto-populated UUID after first heartbeat |

> **Note:** `cloud_url` stores an explicitly selected self-hosted server. Environment variables do not silently replace it.

### Environment Variables

| Variable | Description |
|----------|-------------|
| `BEACON_API_KEY` | User API key for `beacon cloud login` when not using `--api-key` |
| `BEACON_DEVICE_NAME` | Default device name when `--name` is omitted |
| `BEACON_HOME` | Override Beacon data directory (default `~/.beacon`) |

## Systemd Service

### Installation

Install the single master service explicitly:

```bash
beacon service install
```

This installs a user service normally, or a system service when run as root.
Bootstrap registers projects with the master and never installs systemd units.
The master supervises deployment watchers and monitoring children as subprocesses.

### Manual Installation

If you need to install manually:

```bash
# Create the service file
cat > ~/.config/systemd/user/beacon-master.service << 'EOF'
[Unit]
Description=Beacon Master Agent
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
ExecStart=/usr/local/bin/beacon start --foreground
Restart=on-failure
RestartSec=30

[Install]
WantedBy=default.target
EOF

# Enable and start
systemctl --user daemon-reload
systemctl --user enable beacon-master.service
systemctl --user start beacon-master.service
```

### Service Management

```bash
# Check status
systemctl --user status beacon-master.service

# View logs
journalctl --user -u beacon-master.service -f

# Restart after config changes
systemctl --user restart beacon-master.service

# Stop
systemctl --user stop beacon-master.service
```

## Heartbeat Payload

The master agent sends the following data to `POST /agent/heartbeat`:

```json
{
  "hostname": "my-server",
  "ip_address": "192.168.1.100",
  "tags": ["beacon-master"],
  "agent_version": "1.0.0",
  "device_name": "my-homelab-server",
  "os": "linux",
  "arch": "amd64",
  "metadata": {
    "role": "beacon-master"
  }
}
```

The server responds with:

```json
{
  "device_id": "550e8400-e29b-41d4-a716-446655440000"
}
```

The `device_id` is cached in `~/.beacon/config.yaml` for subsequent requests.

## Master vs Monitor Heartbeats

You can run both `beacon start` and `beacon monitor` with heartbeats enabled:

| Scenario | master | monitor heartbeat | Use Case |
|----------|--------|-------------------|----------|
| Machine only | ✓ | - | Device visibility, no project monitoring |
| Project only | - | ✓ | Project health includes device heartbeat |
| Both | ✓ | ✓ | Separate machine/project health reporting |

### When to Use Both

- **Large deployments**: Machine health separate from application health
- **Multiple projects**: One machine heartbeat + multiple project monitors
- **Redundancy**: Backup heartbeat if monitor stops

### When Monitor Heartbeat is Enough

For most single-project deployments, enabling `report.heartbeat.enabled: true` in your `monitor.yml` is sufficient. The monitor sends heartbeats with system metrics.

## Authentication Flow

The authentication priority for API requests:

1. **UserConfig** (`~/.beacon/config.yaml`): `api_key` field
2. **Agent Identity** (`~/.beacon/config/agent.yml`): `device_token` field (legacy)
3. **Monitor config**: `report.token` or `report.token_name` fields

The `beacon init` command sets up option #1, which is the recommended approach.

## Troubleshooting

### Heartbeat Not Sending

Check if cloud reporting is enabled:

```bash
cat ~/.beacon/config.yaml | grep cloud_reporting_enabled
```

Verify API key is set and check the selected server URL:

```bash
cat ~/.beacon/config.yaml | grep api_key
beacon config show | grep cloud_api_base
```

### Authentication Errors

If you see `401 Unauthorized`:

1. Verify your API key is correct
2. Check the cloud URL includes `/api` suffix
3. Ensure the API key is a user key (starts with `usr_`)

### Service Won't Start

Check for configuration errors:

```bash
# Test manually
beacon start

# Check logs
journalctl --user -u beacon-master.service --no-pager -n 50
```

### Device Not Appearing in Dashboard

1. Check heartbeat is being sent (look for log output)
2. Verify network connectivity to the cloud URL
3. Ensure the device name is unique for your account

## Integration with Bootstrap

When you run `beacon bootstrap`:

```bash
beacon bootstrap myproject
```

The bootstrap process:

1. Prepares the project's environment and registers it in the local inventory.
2. Asks **Start deployment now? [Y/n]**; Enter means Yes.
3. Persists the project and deployment choice in `~/.beacon/config.yaml`.
4. The running master discovers the registration within two seconds. If deployment
   was accepted and the master is stopped, bootstrap starts it in the background.
5. The master starts the deployment watcher immediately and starts monitoring when
   the project's `monitor.yml` exists. Bootstrap reports the request, not deployment
   completion; check `beacon status`, the local Projects dashboard, and project logs.

This works with cloud reporting disabled. No project service is created and the
master is not restarted when another project is added. Previously registered
projects without `deployment_enabled: true` do not start deploying automatically.

You can control this via bootstrap config file:

```yaml
# beacon.bootstrap.yml
cloud_reporting_enabled: false  # cloud is independent of local project supervision
start_deployment: true         # default; false registers without deploying
```

The old `--skip-systemd`, `--system-service`, and `use_system_service` inputs are
deprecated compatibility options and do not install services. Use `beacon service
install` separately to run the master on boot. Existing legacy project units are
not automatically removed; stop and disable them before switching their projects
to master-owned deployment.

### Register a project created by older bootstrap

The master reads its project registrations from `~/.beacon/config.yaml`, separately
from the project inventory. Register an existing project without re-bootstrapping:

```sh
beacon projects add myapp --location "$HOME/beacon/myapp" \
  --config-dir "$HOME/.beacon/config/projects/myapp"
```

This preserves existing project files and any existing enabled/deployment settings.
A new registration does not enable automatic deployment. The running master reloads
registrations within two seconds; use the same user and `BEACON_HOME` as the master.

Monitoring also needs `monitor.yml` in that config directory. If it is missing,
`beacon status` lists the registered project as unknown with "Monitor not configured"
rather than hiding it. Configure actual health checks before expecting health data.
You can generate a monitor using `beacon setup-wizard` in a temporary directory,
review it, then copy `beacon.monitor.yml` into the project's config directory as
`monitor.yml`. The wizard also writes environment/bootstrap templates; keep them
separate from an existing project's deployment environment.

Command checks inherit project environment variables, then the secure env file and
Beacon secrets, without modifying the parent's environment. Legacy
`BEACON_DEPLOY_COMMAND` is accepted when `BEACON_DEPLOY_CMD` is unset. If a Compose
check cannot interpolate a required variable, check that the project environment
points at the intended secure file and that the master user can read it. Do not
paste secret values into diagnostics.

## Legacy: agent.yml

For backward compatibility, Beacon still supports the legacy `~/.beacon/config/agent.yml` file:

```yaml
server_url: https://your-beacon-host.example/api
device_name: homelab-gateway
device_id: ""
device_token: "dtk_..."  # device token (older auth method)
```

The new `~/.beacon/config.yaml` (created by `beacon init`) is preferred. If both exist, `config.yaml` takes precedence.

## Related Documentation

- [README.md](../README.md) - Main documentation
- [LOG_FORWARDING.md](./LOG_FORWARDING.md) - Log forwarding configuration
- [KEY_MANAGEMENT.md](./KEY_MANAGEMENT.md) - API key management

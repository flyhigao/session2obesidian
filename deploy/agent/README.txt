Session2Obsidian Agent (s2o-agent) quick start
============================================

This package contains the s2o-agent binary, a configuration example, this
quick-start file, and a VERSION file. The agent watches the configured Pi/DSH source directories,
packs changed raw files, and uploads them to the center server over WebDAV.
It does not parse, redact, render, or publish the Obsidian vault itself.

1. Install the binary to a stable path
--------------------------------------

The scheduler records the executable path. Install it before running
`schedule install`; reinstalling to a different path requires reinstalling the
schedule.

Linux/macOS:
  chmod +x s2o-agent
  install -m 0755 s2o-agent /usr/local/bin/s2o-agent

Windows (PowerShell; example):
  $dir = "$env:LOCALAPPDATA\s2o-agent"
  New-Item -ItemType Directory -Force $dir | Out-Null
  Copy-Item .\s2o-agent.exe "$dir\s2o-agent.exe"

2. Create configuration and token
---------------------------------

Copy config.example.yaml to:
  Linux/macOS: ~/.config/s2o-agent/config.yaml
  Windows:     %APPDATA%\s2o-agent\config.yaml (or pass --config)

Edit device_id, webdav_url, username, sources, and timezone for this device.
Use exactly one of token_file or token_env. A token file must be a regular,
non-symlink file containing one line with the WebDAV token and (on Unix)
mode 0600. Do not commit config, token files, or credentials.

3. Validate and dry-run
-----------------------

Linux/macOS:
  s2o-agent version
  s2o-agent config-check --config ~/.config/s2o-agent/config.yaml
  s2o-agent run --config ~/.config/s2o-agent/config.yaml --dry-run

Windows:
  s2o-agent.exe version
  s2o-agent.exe config-check --config "$env:APPDATA\s2o-agent\config.yaml"
  s2o-agent.exe run --config "$env:APPDATA\s2o-agent\config.yaml" --dry-run

Dry-run scans and reports without writing state or uploading.

4. Install the schedule
-----------------------

Schedule install is a dry-run unless --apply is provided. First inspect the
planned changes, then apply:

  s2o-agent schedule install --config <config-path> --interval 5
  s2o-agent schedule install --config <config-path> --interval 5 --apply
  s2o-agent schedule status  --config <config-path>

On Linux without an interactive login session, enable linger for the user so
the systemd user timer stays active:
  loginctl enable-linger "$USER"

The agent runs on local-time upload slots controlled by upload_interval_hours
in config.yaml (default 3, i.e. 00:00, 03:00, 06:00, 09:00, 12:00, 15:00, 18:00,
21:00). The interval must divide 24 evenly. `run` may be invoked frequently;
completed slots are skipped unless --force/--full is used.

5. Upload and retry behavior
----------------------------

Uploads use WebDAV PUT to <bundle>.tar.gz.part followed by MOVE to the final
name. State advances only after a successful upload; failed bundles remain in
the local cache for retry. The center server validates bundles and may place
invalid bundles in quarantine.

For full deployment, WebDAV and server-side details, see the repository
README.md and deploy/README.md.

# Changelog

## Unreleased

### Changed

- `love memory check` runs only the definite credential detectors instead of the full scan whose entropy guesses it threw away. On a 521-note, 5 MB repository it went from 41.7 s to 5.4 s with identical findings.

### Fixed

- `love gateway`: remote MCP through a tunnel or port forward returned 403 `invalid Host header` after the move to MCP Go SDK v1.8.0 (its DNS rebinding protection allows only `localhost` on a loopback listener). The host of `gateway.public_url` is now allowed, and the new optional `gateway.allowed_hosts` (`"name"` or `"name:port"`) adds more, for example a tailnet socat entry. Every other `Host` still gets 403, and with neither set only localhost passes, as before. Authentication is unchanged and still runs first.

## v0.2.0

See the GitHub release notes for v0.2.0.

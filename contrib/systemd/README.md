# Nightly memory maintenance (systemd user timer)

Runs `love memory doctor`, `love memory compact --merge` and `love memory index` once a night. It uses no AI and no network, and never pushes.

By default (`DRY=1`) it only writes a report to `~/.local/state/lovemachine/nightly-YYYY-MM-DD.log`. With `DRY=0` it commits any change on a `dream/YYYY-MM-DD` branch and leaves your current branch alone, so you merge what you want.

```sh
install -Dm755 love-memory-nightly.sh ~/.local/share/lovemachine/love-memory-nightly.sh
install -Dm644 love-memory-nightly.service ~/.config/systemd/user/love-memory-nightly.service
install -Dm644 love-memory-nightly.timer ~/.config/systemd/user/love-memory-nightly.timer
mkdir -p ~/.config/lovemachine
printf 'REPO=%s\nLOVE=%s\nDRY=1\n' "$HOME/agent-memory" "$(command -v love)" > ~/.config/lovemachine/nightly.env
systemctl --user daemon-reload
systemctl --user enable --now love-memory-nightly.timer
```

Run it once by hand: `systemctl --user start love-memory-nightly.service`. Stop it: `systemctl --user disable --now love-memory-nightly.timer`.

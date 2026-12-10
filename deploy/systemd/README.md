# systemd units

```sh
install -m 0755 openduty openduty-notify openduty-agent openduty-relay /usr/local/bin/
useradd --system --no-create-home openduty          # core, notify, migrate
useradd --system --no-create-home openduty-agent     # agents (a different user, on purpose)
useradd --system --no-create-home openduty-relay
install -d -m 0750 -o root -g openduty /etc/openduty
install -m 0640 -o root -g openduty openduty.env migrate.env /etc/openduty/   # you write these
cp *.service /etc/systemd/system/ && systemctl daemon-reload
systemctl enable --now openduty-migrate openduty openduty-notify
```

Install only the units you need: an agent host needs just `openduty-agent`.

The units apply systemd sandboxing (no new privileges, strict filesystem
protection, no capabilities, restricted address families, W^X memory). They were
written for the documented systemd options and have not been run through
`systemd-analyze verify` in this repository's CI; run it on your target distribution.

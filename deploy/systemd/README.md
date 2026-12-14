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

Install only the units you need: an agent host needs just `openduty-agent`. On Debian, Ubuntu and Fedora the agent is also
available as a package that does all of this (user, unit, config file); see `guides/install.md`.

The units apply systemd sandboxing (no new privileges, strict filesystem
protection, no capabilities, restricted address families, W^X memory). They were
written for the documented systemd options and are verified in CI with `systemd-analyze verify`, and the agent unit is also run under a booted systemd in a container
(see `deploy/packaging/test-systemd.sh`); run it on your target distribution too.

# A NixOS machine test: boots the module and checks that the agent starts as its own user inside the sandbox and that the
# token file is not copied into the world-readable store. The agent is pointed at a local port that accepts connections
# and never answers, so it waits to enrol and stays up (the same arrangement as deploy/packaging/test-systemd.sh).
{ self }:
{ pkgs, ... }: {
  name = "openduty-agent";
  nodes.machine = { pkgs, ... }: {
    imports = [ self.nixosModules.default ];
    services.openduty-agent = {
      enable = true;
      server = "127.0.0.1:9099";
      environmentFile = "/etc/openduty-agent.env";
      extraEnvironment.OPENDUTY_INSECURE = "true";
    };
    systemd.services.listener = {
      wantedBy = [ "multi-user.target" ];
      before = [ "openduty-agent.service" ];
      preStart = ''
        umask 077
        echo "OPENDUTY_ENROL_TOKEN=odenr_$(cat /proc/sys/kernel/random/uuid)" > /etc/openduty-agent.env
      '';
      serviceConfig.ExecStart = "${pkgs.socat}/bin/socat TCP-LISTEN:9099,fork,reuseaddr SYSTEM:'sleep 3600'";
    };
  };
  testScript = ''
    machine.wait_for_unit("listener.service")
    machine.wait_for_unit("openduty-agent.service")
    machine.succeed("systemctl is-active openduty-agent.service")
    # Its own unprivileged user, no capabilities, no new privileges. The stand-in server never answers, so the agent gives up
    # after a while and systemd starts it again; read the process id afresh on every attempt so a restart in between cannot fail the check.
    machine.wait_until_succeeds(
        "pid=$(systemctl show -p MainPID --value openduty-agent.service); [ \"$pid\" != 0 ] "
        "&& [ \"$(stat -c %U /proc/$pid)\" = openduty-agent ] "
        "&& grep -q '^CapEff:[[:space:]]*0000000000000000' /proc/$pid/status "
        "&& grep -q '^NoNewPrivs:[[:space:]]*1' /proc/$pid/status",
        timeout=120,
    )
    for prop in ["NoNewPrivileges=yes", "ProtectSystem=strict", "PrivateTmp=yes", "PrivateDevices=yes", "MemoryDenyWriteExecute=yes"]:
        machine.succeed(f"systemctl show openduty-agent.service | grep -qx '{prop}'")
    machine.succeed("test -d /var/lib/openduty-agent")
    # The token was read from the file, and the store does not hold it.
    token = machine.succeed("cut -d= -f2 /etc/openduty-agent.env").strip()
    assert token.startswith("odenr_")
    machine.fail(f"grep -rF '{token}' /nix/store/*openduty* 2>/dev/null | grep -q .")
    machine.succeed("systemctl cat openduty-agent.service | grep -q '^EnvironmentFile=/etc/openduty-agent.env'")
    # No update machinery: the agent never updates itself.
    machine.fail("systemctl list-timers --all | grep -i openduty")
    # The command is on the machine's PATH and reports its release.
    machine.succeed("openduty-agent --version | grep -q '^v'")
  '';
}

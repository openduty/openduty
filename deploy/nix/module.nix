# NixOS module for the OpenDuty check agent.
#
#   services.openduty-agent = {
#     enable = true;
#     server = "core.example.com:9090";
#     # A file outside the Nix store (sops-nix or agenix path, or one you create by hand) holding the single-use token on
#     # the FIRST start:  OPENDUTY_ENROL_TOKEN=odenr_...   Afterwards the agent keeps its identity and the line can go.
#     environmentFile = "/run/secrets/openduty-agent.env";
#   };
#
# The sandbox is the one the packaged unit (deploy/systemd/openduty-agent.service) uses: no capabilities, no new
# privileges, a read-only system, a private /tmp, and an unprivileged user. deploy/nix/test-module.sh fails if the two drift.
{ config, lib, pkgs, ... }:

let
  cfg = config.services.openduty-agent;
in
{
  options.services.openduty-agent = {
    enable = lib.mkEnableOption "the OpenDuty check agent (an outbound-only vantage point)";

    package = lib.mkOption {
      type = lib.types.package;
      defaultText = lib.literalExpression "the openduty-agent package of this flake";
      description = "The agent to run.";
    };

    server = lib.mkOption {
      type = lib.types.str;
      example = "core.example.com:9090";
      description = "Where core's agent port is (host:port).";
    };

    environmentFile = lib.mkOption {
      type = lib.types.nullOr lib.types.path;
      default = null;
      example = "/run/secrets/openduty-agent.env";
      description = ''
        A file read by systemd as root before the agent starts, kept outside the Nix store so the token is never world
        readable. Put `OPENDUTY_ENROL_TOKEN=odenr_...` here for the first start. The path is not copied into the store:
        give it as a string, not as a path literal.
      '';
    };

    extraEnvironment = lib.mkOption {
      type = lib.types.attrsOf lib.types.str;
      default = { };
      description = "More OPENDUTY_* settings for the agent that are not secret. These end up in the world-readable store.";
    };

    user = lib.mkOption { type = lib.types.str; default = "openduty-agent"; description = "The unprivileged user the agent runs as."; };
    group = lib.mkOption { type = lib.types.str; default = "openduty-agent"; description = "Its group."; };
  };

  config = lib.mkIf cfg.enable {
    users.users.${cfg.user} = {
      isSystemUser = true;
      group = cfg.group;
      home = "/var/lib/openduty-agent";
      description = "OpenDuty check agent";
    };
    users.groups.${cfg.group} = { };

    environment.systemPackages = [ cfg.package ];

    systemd.services.openduty-agent = {
      description = "OpenDuty check agent (outbound-only vantage point)";
      after = [ "network-online.target" ];
      wants = [ "network-online.target" ];
      wantedBy = [ "multi-user.target" ];
      # Settings that are not secret are in the unit; the token is only in environmentFile.
      environment = {
        OPENDUTY_SERVER = cfg.server;
        OPENDUTY_STATE_DIR = "/var/lib/openduty-agent";
      } // cfg.extraEnvironment;
      serviceConfig = {
        Type = "simple";
        User = cfg.user;
        Group = cfg.group;
        ExecStart = lib.getExe cfg.package;
        Restart = "always";
        RestartSec = 2;
        StateDirectory = "openduty-agent";
        # Nothing here starts an update timer: the agent never updates itself, `nixos-rebuild` does.
        NoNewPrivileges = true;
        ProtectSystem = "strict";
        ProtectHome = true;
        PrivateTmp = true;
        PrivateDevices = true;
        ProtectKernelTunables = true;
        ProtectKernelModules = true;
        ProtectControlGroups = true;
        RestrictAddressFamilies = [ "AF_INET" "AF_INET6" "AF_UNIX" ];
        RestrictNamespaces = true;
        LockPersonality = true;
        MemoryDenyWriteExecute = true;
        RestrictRealtime = true;
        SystemCallArchitectures = "native";
        CapabilityBoundingSet = "";
        AmbientCapabilities = "";
        UMask = "0077";
      } // lib.optionalAttrs (cfg.environmentFile != null) { EnvironmentFile = cfg.environmentFile; };
    };
  };
}

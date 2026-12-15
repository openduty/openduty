# Compares the sandbox of the NixOS module with the packaged unit (deploy/systemd/openduty-agent.service) and returns
# the differences: an empty list means they agree. Used by test-module.sh. Only the hardening and identity keys are compared:
# paths (ExecStart, EnvironmentFile) and the environment are expected to differ.
{ flake, system }:
let
  lib = flake.inputs.nixpkgs.lib;
  evaluated = lib.nixosSystem {
    inherit system;
    modules = [
      flake.nixosModules.default
      {
        services.openduty-agent = { enable = true; server = "core.example.com:9090"; environmentFile = "/run/secrets/openduty-agent.env"; };
        fileSystems."/" = { device = "x"; fsType = "ext4"; };
        boot.loader.grub.enable = false;
        system.stateVersion = "25.05";
      }
    ];
  };
  module = evaluated.config.systemd.services.openduty-agent.serviceConfig;

  unit = builtins.readFile ../systemd/openduty-agent.service;
  lines = lib.splitString "\n" unit;
  service = let
    start = lib.lists.findFirstIndex (l: l == "[Service]") (builtins.length lines) lines;
    after = lib.drop (start + 1) lines;
    stop = lib.lists.findFirstIndex (l: lib.hasPrefix "[" l) (builtins.length after) after;
  in lib.take stop after;
  pairs = lib.concatMap (l:
    let m = builtins.match "([A-Za-z]+)=(.*)" l; in
    if m == null then [ ] else [ { name = builtins.elemAt m 0; value = builtins.elemAt m 1; } ]) service;

  compared = [
    "User" "Group" "NoNewPrivileges" "ProtectSystem" "ProtectHome" "PrivateTmp" "PrivateDevices" "ProtectKernelTunables"
    "ProtectKernelModules" "ProtectControlGroups" "RestrictAddressFamilies" "RestrictNamespaces" "LockPersonality"
    "MemoryDenyWriteExecute" "RestrictRealtime" "SystemCallArchitectures" "CapabilityBoundingSet" "AmbientCapabilities"
    "UMask" "StateDirectory" "Restart" "RestartSec" "Type"
  ];
  render = v:
    if v == true then "true" else if v == false then "false"
    else if builtins.isList v then lib.concatStringsSep " " v
    else toString v;
  norm = v: { "yes" = "true"; "true" = "true"; "no" = "false"; "false" = "false"; }.${v} or v;
  shipped = lib.listToAttrs (map (p: lib.nameValuePair p.name p.value) pairs);
in
lib.concatMap (k:
  let
    s = shipped.${k} or null;
    m = if module ? ${k} then render module.${k} else null;
  in
  if s == null then [ "${k}: the shipped unit does not set it" ]
  else if m == null then [ "${k}: the module does not set it (shipped: ${s})" ]
  else if norm s != norm m then [ "${k}: shipped '${s}', module '${m}'" ]
  else [ ]) compared

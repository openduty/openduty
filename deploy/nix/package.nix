# openduty-agent built from source with buildGoModule. Nix builds from source, so the release binaries' cosign signatures
# do not apply here: the source is pinned by the flake lock (and by `rev` when you pin a tag), and vendorHash pins every
# Go dependency. `version` is the release without its v; the commit is added as build metadata so a binary can be traced.
{ lib, buildGoModule, version, rev ? null }:

buildGoModule {
  pname = "openduty-agent";
  inherit version;

  src = lib.fileset.toSource {
    root = ../..;
    fileset = lib.fileset.unions [
      ../../go.mod
      ../../go.sum
      ../../cmd
      ../../internal
      ../../incidentverify/verify.go
      ../../examples/custom-agent/banner
      ../../proto
    ];
  };

  # Updated by deploy/nix/update-hash.sh whenever go.mod or go.sum changes.
  vendorHash = lib.fileContents ./vendor-hash;

  subPackages = [ "cmd/openduty-agent" ];
  env.CGO_ENABLED = "0";
  ldflags = [
    "-s"
    "-w"
    "-X github.com/openduty/openduty/internal/version.Version=v${version}${lib.optionalString (rev != null) "+${rev}"}"
  ];
  # The agent's tests need a database in places; the repository's own CI runs them. Here the package is only built.
  doCheck = false;

  meta = {
    description = "OpenDuty check agent: an outbound-only vantage point for HTTP, TCP, TLS, DNS, ping and host checks";
    homepage = "https://github.com/openduty/openduty";
    license = lib.licenses.mit;
    mainProgram = "openduty-agent";
    platforms = lib.platforms.linux ++ lib.platforms.darwin;
  };
}

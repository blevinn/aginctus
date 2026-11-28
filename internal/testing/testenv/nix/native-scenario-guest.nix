# Opt-in direct-guest scenario image module.
# The fixture is never started automatically. Its commands are identical
# to the existing batch VM assertions, not caller-supplied shell strings.
{
  self,
  nixpkgs,
  system,
  joinedLifecycle ? false,
}:
let
  scenario = if joinedLifecycle then "native-joined-lifecycle" else "native-instance";
  fixture =
    if joinedLifecycle then
      import ../../../../tests/nix/vm-harness/native-accepted-incus-observation-fixture.nix {
        inherit
          self
          nixpkgs
          system
          joinedLifecycle
          ;
      }
    else
      import ../../../../tests/nix/vm-harness/native-instance-fixture.nix {
        inherit self nixpkgs system;
      };
in
{ pkgs, ... }:
let
  script = pkgs.writeText "testenv-${scenario}-fixture.py" (
    builtins.readFile ./direct-guest.py
    + "\ntry:\n    "
    + builtins.replaceStrings [ "\n" ] [ "\n    " ] fixture.script
    + "\nexcept Exception:\n    raise SystemExit(64 + min(machine.step, 63)) from None\n"
  );
in
{
  imports = [ fixture.module ];
  environment.systemPackages = [
    pkgs.bash
    pkgs.jq
    pkgs.util-linux
  ];
  systemd.services."aginctus-testenv-${scenario}" = {
    description = "Fixed ${scenario} disposable guest scenario";
    serviceConfig = {
      Type = "oneshot";
      RemainAfterExit = true;
      TimeoutStartSec = "30min";
      UMask = "0077";
    };
    # All mutations target the guest-local daemon. The admitted VM image
    # and outer worker are the boundary, not this service or DMI alone.
    script = ''
      export PATH=/run/current-system/sw/bin
      systemd-detect-virt --vm --quiet
      test -z "$(incus list --format csv)"
      exec ${pkgs.python3}/bin/python3 -I ${script}
    '';
  };
}

# Incus owns the OUTER test VM. This is a separate image from the
# NixOS test-driver QEMU batch guest, and cannot access pilot credentials.
{
  self,
  nixpkgs,
  system,
  nativeInstance ? false,
  joinedLifecycle ? false,
}:
assert !(nativeInstance && joinedLifecycle);
let
  pkgs = import nixpkgs { inherit system; };
  nestedKvmProbe = pkgs.writeShellScriptBin "aginctus-testenv-kvm-probe" ''
    exec ${pkgs.python3}/bin/python3 ${./kvm_probe.py} ${pkgs.qemu}/bin/qemu-system-x86_64
  '';
  guest = nixpkgs.lib.nixosSystem {
    inherit system;
    modules = [
      "${nixpkgs}/nixos/modules/virtualisation/incus-virtual-machine.nix"
      (
        if nativeInstance || joinedLifecycle then
          import ./native-scenario-guest.nix {
            inherit
              self
              nixpkgs
              system
              joinedLifecycle
              ;
          }
        else
          import ../../../../tests/nix/vm-harness/aginctus-host.nix { inherit self system; }
      )
      (
        { lib, pkgs, ... }:
        {
          system.stateVersion = "26.05";
          # The Incus VM image module supplies the Incus agent loader, EFI
          # boot and qcow2 output. Explicitly retain the native guest agent.
          virtualisation.incus.agent.enable = true;
          # The shared host module supplies the inner Incus daemon,
          # Aginctus NixOS integration and pinned workload image identity.

          # No guest network configuration, DHCP, SSH, credentials or
          # writable host mounts. Outer instance policy also has NO NIC.
          networking.useDHCP = false;
          networking.networkmanager.enable = lib.mkForce false;
          systemd.network.enable = lib.mkForce false;
          services.openssh.enable = lib.mkForce false;

          environment.systemPackages = [
            pkgs.git
            pkgs.util-linux
            nestedKvmProbe
          ];
        }
      )
    ];
  };
  disk = guest.config.system.build.qemuImage;
  # Incus rejects a zero creation_date as missing. Keep the metadata and
  # tar timestamp deterministic, but use a positive Unix timestamp.
  imageTimestamp = 1;
  # The VM image is intentionally NOT an unconditional flake check: creating
  # a full NixOS disk is a large, explicitly requested operator build.
  image =
    pkgs.runCommand "aginctus-testenv-incus-vm-image"
      {
        nativeBuildInputs = [
          pkgs.gnutar
          pkgs.xz
        ];
      }
      ''
            set -euo pipefail
            shopt -s nullglob
            disks=(${disk}/*.qcow2)
            if [ "''${#disks[@]}" -ne 1 ]; then
              echo "expected precisely one pinned NixOS qcow2 disk" >&2
              exit 1
            fi
            mkdir -p "$out"
            cp -- "''${disks[0]}" "$out/disk.qcow2"
            chmod 0444 "$out/disk.qcow2"
            mkdir -p meta
            cat > meta/metadata.yaml <<'YAML'
        architecture: x86_64
        creation_date: ${toString imageTimestamp}
        properties:
          os: NixOS
          description: Aginctus isolated disposable test VM${
            if nativeInstance then
              " (native-instance)"
            else if joinedLifecycle then
              " (native-joined-lifecycle)"
            else
              ""
          }
          type: virtual-machine
        YAML
            tar --sort=name --mtime='@${toString imageTimestamp}' --owner=0 --group=0 --numeric-owner \
              -C meta -cJf "$out/metadata.tar.xz" metadata.yaml
            chmod 0444 "$out/metadata.tar.xz"
      '';
in
{
  inherit guest image;
}

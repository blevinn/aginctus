# Focused read-only observation with a same-UID pin and a real restricted TLS session.
{
  self,
  nixpkgs,
  system,
  joinedLifecycle ? false,
}:
let
  pkgs = import nixpkgs { inherit system; };
  fixture = import ./native-accepted-incus-observation-fixture.nix {
    inherit
      self
      nixpkgs
      system
      joinedLifecycle
      ;
  };
in
pkgs.testers.runNixOSTest {
  name =
    if joinedLifecycle then
      "aginctus-native-joined-lifecycle"
    else
      "aginctus-native-accepted-incus-observation";
  nodes.machine = {
    imports = [ fixture.module ];
    virtualisation = {
      memorySize = 4096;
      diskSize = 16384;
      cores = 2;
    };
  };
  testScript = ''
    start_all()
    ${fixture.script}
  '';
}

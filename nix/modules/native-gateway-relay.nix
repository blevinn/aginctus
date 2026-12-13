{ config, lib, ... }:
let
  cfg = config.services.aginctus;
  relay = cfg.nativeGatewayRelay;
  bin = "${cfg.package}/bin/aginctus";
  arg = lib.escapeShellArg;
  args = lib.concatMapStringsSep " " arg [ relay.bridge relay.listenIP relay.upstreamIP ];
in
{
  options.services.aginctus.nativeGatewayRelay = {
    enable = lib.mkEnableOption "manually activated protected native gateway relay";
    bridge = lib.mkOption { type = lib.types.str; description = "Independently administered logical project bridge."; };
    listenIP = lib.mkOption { type = lib.types.str; description = "Exact private IPv4 address of that host bridge."; };
    upstreamIP = lib.mkOption { type = lib.types.str; description = "Independently verified fixed private LiteLLM management IPv4."; };
    placementGrant = lib.mkOption { type = lib.types.str; description = "Absolute runtime path to the protected gateway grant."; };
    operatorConfig = lib.mkOption { type = lib.types.str; description = "Absolute protected runtime operator configuration path."; };
    hostGrant = lib.mkOption { type = lib.types.str; description = "Absolute independent workload host grant path."; };
  };
  config = lib.mkIf (cfg.enable && relay.enable) {
    assertions = [{
      assertion = builtins.match "[A-Za-z0-9][A-Za-z0-9_-]*" relay.bridge != null
        && builtins.all (v: builtins.match "[0-9]+\\.[0-9]+\\.[0-9]+\\.[0-9]+" v != null) [ relay.listenIP relay.upstreamIP ]
        && relay.listenIP != relay.upstreamIP
        && builtins.all (v: lib.hasPrefix "/" v && !(lib.hasPrefix "/nix/store/" v)) [ relay.placementGrant relay.operatorConfig relay.hostGrant ];
      message = "native gateway relay requires explicit private bridge addresses and administrator runtime grant paths";
    }];
    # No wantedBy or firewall changes. Administrator must explicitly activate
    # both the socket and service after independently approving host policy.
    systemd.sockets.aginctus-native-gateway-relay = {
      socketConfig = {
        ListenStream = "${relay.listenIP}:4000";
        BindToDevice = relay.bridge;
        Accept = false;
      };
    };
    systemd.services.aginctus-native-gateway-relay = {
      serviceConfig = {
        Type = "exec";
        DynamicUser = true;
        NoNewPrivileges = true;
        CapabilityBoundingSet = "";
        PrivateTmp = true;
        ProtectSystem = "strict";
        ProtectHome = true;
        UMask = "0077";
        InaccessiblePaths = [ "/var/lib/incus" "/var/lib/aginctus/protected-gateway" ];
        # Root preflight runs as a separate unit, not as this network process.
        ExecStart = "${bin} serve gateway-relay ${args}";
      };
      requires = [ "aginctus-native-gateway-relay.socket" "incus.service" "aginctus-native-gateway-relay-preflight.service" ];
      after = [ "aginctus-native-gateway-relay.socket" "incus.service" "aginctus-native-gateway-relay-preflight.service" ];
    };
    systemd.services.aginctus-native-gateway-relay-preflight = {
      after = [ "incus.service" ];
      requires = [ "incus.service" ];
      serviceConfig = {
        Type = "oneshot";
        User = "root";
        ExecStart = "${bin} internal gateway-relay-preflight ${arg relay.placementGrant} ${arg relay.operatorConfig} ${arg relay.hostGrant} ${args}";
      };
    };
  };
}

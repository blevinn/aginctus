# Opt-in installed bootstrap, mTLS read and exact-grant CAS exercise. All
# Incus resources and ephemeral credentials live inside the disposable VM.
{
  self,
  nixpkgs,
  system,
  gatewayStartup ? false,
}:
let
  pkgs = import nixpkgs { inherit system; };
  cli = self.packages.${system}.aginctus;
  project = "accepted-environments";
  protectedProject = "accepted-protected";
  mount = "/var/lib/aginctus-project-state";
  serviceUID = 910;
  incusIP = "10.89.37.1";
  serviceIP = "10.89.37.2";
  bridgeSocket = "/run/aginctus-workload-bridge.sock";
  hostGrant = "/etc/aginctus-workload-host.json";
  mkGuest =
    address: isState:
    nixpkgs.lib.nixosSystem {
      inherit system;
      modules = [
        "${nixpkgs}/nixos/maintainers/scripts/incus/incus-container-image.nix"
        self.nixosModules.aginctusProjectState
        {
          system.stateVersion = "26.05";
          networking.useDHCP = false;
          networking.interfaces.eth0.ipv4.addresses = [
            {
              inherit address;
              prefixLength = 24;
            }
          ];
          networking.firewall.interfaces.eth0.allowedTCPPorts = [ 8444 ];
          services.aginctus-project-state = {
            enable = isState;
            uid = serviceUID;
          };
          environment.systemPackages = [
            cli
            pkgs.util-linux
          ];
        }
      ];
    };
  guestImage = mkGuest serviceIP true;
  workerImage = mkGuest "10.89.37.3" false;
in
pkgs.testers.runNixOSTest {
  name = "aginctus-environment-project-state-incus";
  nodes.machine = { ... }: {
    system.stateVersion = "26.05";
    networking.dhcpcd.allowInterfaces = [ "eth0" ];
    boot.kernel.sysctl = {
      "net.bridge.bridge-nf-call-iptables" = 0;
      "net.bridge.bridge-nf-call-ip6tables" = 0;
    };
    networking.nftables.enable = true;
    networking.firewall.interfaces.state-mgmt.allowedTCPPorts = [ 8443 ];
    networking.firewall.interfaces.gateway-mgmt = {
      allowedTCPPorts = [ 53 19090 ];
      allowedUDPPorts = [
        53
        67
      ];
    };
    virtualisation = {
      memorySize = if gatewayStartup then 8192 else 4096;
      diskSize = if gatewayStartup then 32768 else 16384;
      cores = 2;
      incus.enable = true;
      incus.package = pkgs.incus;
    };
    users.users.stateoperator = {
      isNormalUser = true;
      extraGroups = [ "workload-observer" ];
    };
    users.groups.workload-observer = { };
    systemd.sockets.workload-bridge.socketConfig = {
      ListenStream = bridgeSocket;
      Accept = true;
      SocketGroup = "workload-observer";
      SocketMode = "0660";
    };
    systemd.services."workload-bridge@".serviceConfig = {
      ExecStart = "${cli}/bin/aginctus internal workload-bridge-observe ${hostGrant}";
      StandardInput = "socket";
      StandardOutput = "socket";
      StandardError = "journal";
    };
    environment.systemPackages = [
      cli
      pkgs.incus
      pkgs.jq
      pkgs.openssl
      pkgs.curl
      pkgs.strace
    ];
  };

  testScript = ''
    import hashlib
    import json
    import shlex
    import sys
    from typing import Any

    startup = ${if gatewayStartup then "True" else "False"}
    start_all()
    machine.wait_for_unit("incus.service", timeout=60)
    machine.succeed("incus admin init --auto --storage-backend dir")

    # Keys stay in the VM and are never copied into Nix or returned by succeed().
    private = "/run/state-test"
    machine.succeed(f"install -d -m 0700 {private}")

    def certificate(name, extension):
        machine.succeed(f"umask 077 && openssl req -x509 -newkey rsa:2048 -nodes -days 1"
                        f" -subj /CN={name} -addext {shlex.quote(extension)}"
                        f" -keyout {private}/{name}.key -out {private}/{name}.crt >/dev/null 2>&1")

    certificate("incus", "subjectAltName=IP:${incusIP}")
    certificate("state", "subjectAltName=IP:${serviceIP}")
    for name in ("service", "promoter", "member"):
        certificate(name, "extendedKeyUsage=clientAuth")

    machine.succeed("systemctl stop incus.socket incus.service",
                    f"install -m 0600 {private}/incus.key /var/lib/incus/server.key",
                    f"install -m 0644 {private}/incus.crt /var/lib/incus/server.crt",
                    "systemctl start incus.socket incus.service")
    machine.wait_for_unit("incus.service", timeout=60)
    machine.succeed("incus network create state-mgmt ipv4.address=${incusIP}/24 ipv4.dhcp=false ipv4.nat=false ipv6.address=none"
                    " ipv4.routing=false ipv4.dhcp.gateway=none user.aginctus.managed=true user.aginctus.resource=management-network",
                    "incus config set core.https_address=${incusIP}:8443")
    machine.succeed("incus project create ${project} -c restricted=true -c features.images=true"
                    " -c features.profiles=true -c features.storage.volumes=true -c features.networks=false"
                    " -c user.aginctus.managed=true -c user.aginctus.resource=deployment-project"
                    " -c user.aginctus.deployment=${project} -c restricted.devices.nic=managed"
                    " -c restricted.devices.disk=managed -c restricted.networks.access=state-mgmt"
                    " -c restricted.storage-pools.access=default")
    machine.succeed("incus project create ${protectedProject} -c restricted=true -c features.images=true"
                    " -c features.profiles=true -c features.storage.volumes=true -c features.networks=false"
                    " -c user.aginctus.managed=true -c user.aginctus.resource=deployment-project"
                    " -c user.aginctus.deployment=${protectedProject} -c user.aginctus.logical-project=${project}"
                    " -c restricted.devices.nic=managed -c restricted.devices.disk=managed"
                    " -c restricted.networks.access=state-mgmt -c restricted.storage-pools.access=default")
    machine.succeed("incus project create foreign-environment -c features.storage.volumes=true")
    for name in ("service", "promoter", "member"):
        machine.succeed(f"incus config trust add-certificate {private}/{name}.crt --name {name} --restricted --projects ${project}")

    def fingerprint(name):
        return machine.succeed(f"set -o pipefail; openssl x509 -in {private}/{name}.crt -outform DER | sha256sum").split()[0]

    def compact(data):
        return json.dumps(data, separators=(",", ":"))

    def save(path, data):
        machine.succeed(f"umask 077 && printf '%s' {shlex.quote(compact(data))} >{path}")

    binding = {"serverId": "sha256:" + fingerprint("incus"), "project": "${project}"}
    descriptors = [
        {"id": "11111111-1111-4111-8111-111111111111", "name": "development", "binding": binding},
        {"id": "22222222-2222-4222-8222-222222222222", "name": "testing", "binding": binding},
    ]
    enrollment = {"apiVersion": "aginctus.io/environment-enrollment/v1alpha1", "items": descriptors}
    machine.succeed("incus project set ${project} " + shlex.quote("user.aginctus.environments=" + compact(enrollment)))

    def compose(path, data, files):
        # jq gets private bytes directly from VM files, not the driver or argv.
        args = " ".join(f"--rawfile {field} {private}/{file}" for field, file in files.items())
        transform = "." + "".join(f" | .{field} = $" + field for field in files)
        machine.succeed(f"umask 077 && printf '%s' {shlex.quote(compact(data))}"
                        f" | jq -c {args} {shlex.quote(transform)} >{path}")

    def incus_config():
        return {"apiVersion": "aginctus.dev/restricted-operator-read/v1alpha1",
                "endpoint": "https://${incusIP}:8443", "project": "${project}",
                "trustedServerSha256": binding["serverId"].split(":", 1)[1]}

    def transport_files(name):
        return {"serverCertificatePem": "incus.crt", "clientCertificatePem": name + ".crt",
                "clientPrivateKeyPem": name + ".key"}

    compose(private + "/incus.json", incus_config(), transport_files("service"))
    save(private + "/bootstrap.json", {"apiVersion": "aginctus.dev/project-state-bootstrap/v1alpha1", "binding": binding,
                                      "serviceUid": ${toString serviceUID}, "mountPath": "${mount}",
                                      "operatorConfigFile": "/run/aginctus/incus.json"})
    machine.succeed(f"cat {private}/promoter.crt {private}/member.crt >{private}/peers.pem")
    compose(private + "/state.json", {"apiVersion": "aginctus.dev/project-state-read-service/v1alpha1",
             "project": "${project}", "listenAddress": "${serviceIP}:8444", "mountPath": "${mount}",
              "operatorConfigFile": "/run/aginctus/incus.json", "promotionPolicyFile": "/etc/aginctus/promotion.json",
              "executionPolicyFile": "/etc/aginctus/execution.json"},
            {"serviceCertificatePem": "state.crt", "servicePrivateKeyPem": "state.key", "trustedClientCertificatesPem": "peers.pem"})

    operator_dir = "/home/stateoperator/state"
    machine.succeed(f"install -d -m 0700 -o stateoperator {operator_dir}")
    machine.succeed("incus image import ${guestImage.config.system.build.metadata}/tarball/* ${guestImage.config.system.build.tarball}/tarball/* --alias state-guest --project ${protectedProject}", timeout=180)
    machine.succeed("incus image import ${workerImage.config.system.build.metadata}/tarball/* ${workerImage.config.system.build.tarball}/tarball/* --alias worker-guest --project ${project}", timeout=180)
    image = machine.succeed("incus image info worker-guest --project ${project} | awk '/^Fingerprint:/ { print $2 }'").strip()
    state_image = machine.succeed("incus image info state-guest --project ${protectedProject} | awk '/^Fingerprint:/ { print $2 }'").strip()
    gateway_project = "protected-gateway"
    gateway_env = descriptors[1]["id"]
    gateway_base = "ag-" + gateway_env.replace("-", "")
    pg, llm, volume = gateway_base + "-pg", gateway_base + "-llm", gateway_base + "-pgdata"
    gateway_scope = f"--project {gateway_project}"
    gateway_network = "gateway-mgmt" if startup else "state-mgmt"
    if startup:
        machine.succeed("incus network create gateway-mgmt ipv4.address=10.89.38.1/24 ipv4.dhcp=true ipv4.nat=false"
                        " ipv4.routing=false ipv4.dhcp.gateway=none ipv6.address=none dns.mode=managed"
                        " user.aginctus.managed=true user.aginctus.resource=management-network")
    machine.succeed(f"incus project create {gateway_project} -c restricted=true -c features.images=true"
                    " -c features.profiles=true -c features.storage.volumes=true -c features.networks=false"
                    f" -c user.aginctus.managed=true -c user.aginctus.resource=deployment-project -c user.aginctus.deployment={gateway_project}"
                    f" -c user.aginctus.logical-project=${project} -c user.aginctus.protected-purpose=gateway -c user.aginctus.environment-id={gateway_env}"
                    " -c restricted.devices.nic=managed -c restricted.devices.disk=managed"
                    f" -c restricted.networks.access={gateway_network} -c restricted.storage-pools.access=default")
    # Local test images exercise exact Incus fingerprint and attachment observation;
    # the read-only preview does not establish OCI provenance.
    if not startup:
        for alias, source in (("state-guest", "${protectedProject}"), ("worker-guest", "${project}")):
            machine.succeed(f"incus image copy {alias} local: --project {source} --target-project {gateway_project} --alias {alias}", timeout=180)
        machine.succeed(f"incus storage volume create default {volume} {gateway_scope} security.shifted=true"
                        f" user.aginctus.managed=true user.aginctus.resource=gateway-postgres-volume"
                        f" user.aginctus.deployment={gateway_project} user.aginctus.environment-id={gateway_env}")
        for instance, alias, role in ((pg, "worker-guest", "postgres"), (llm, "state-guest", "litellm")):
            machine.succeed(f"incus init {alias} {instance} {gateway_scope} --no-profiles --storage default"
                            f" -c user.aginctus.managed=true -c user.aginctus.resource=gateway-instance -c user.aginctus.role={role}"
                            f" -c user.aginctus.deployment={gateway_project} -c user.aginctus.environment-id={gateway_env}", timeout=180)
            machine.succeed(f"incus config device add {instance} management nic network=state-mgmt name=eth0 ipv4.gateway=none {gateway_scope}")
        machine.succeed(f"incus config device add {pg} database disk pool=default source={volume} path=/var/lib/postgresql/data {gateway_scope}")

    def gateway_image(alias, fingerprint, repository, digest):
        return {"registry": "docker.io", "repository": repository, "architecture": "amd64", "variant": "",
                "manifestDigest": "sha256:" + digest * 64, "configDigest": "sha256:" + "c" * 64,
                "incusFingerprint": fingerprint, "alias": alias}

    def pinned_image(registry, repository, alias, manifest, config, layers):
        return {"registry": registry, "repository": repository, "architecture": "amd64", "variant": "",
                "manifestDigest": "sha256:" + manifest, "configDigest": "sha256:" + config,
                "incusFingerprint": layers, "alias": alias}

    grants = []
    for i, desc in enumerate(descriptors):
        candidate: dict[str, Any] = {"apiVersion": "aginctus.dev/environment/v1alpha1", "kind": "EnvironmentCandidate",
                     "environment": desc, "selectedWorkloads": [], "workloads": []}
        if i == 0:
            candidate["selectedWorkloads"] = ["worker"]
            candidate["workloads"] = [{"id": "worker", "instanceName": "selected-worker", "instanceType": "container",
                                       "imageFingerprint": image, "profiles": [], "ensureRunning": True,
                                       "native": {"runtime": "fixture", "storagePool": "default", "managementNetwork": "state-mgmt"}}]
            candidate["herdr"] = {"instanceName": "fixture-herdr", "imageFingerprint": image,
                                  "storagePool": "default", "managementNetwork": "state-mgmt", "allowStateBootstrap": True}
        else:
            candidate["selectedWorkloads"] = ["gateway-client"]
            candidate["workloads"] = [{"id": "gateway-client", "instanceName": "gateway-client", "instanceType": "container",
                                       "imageFingerprint": image, "profiles": [], "ensureRunning": True,
                                       "native": {"runtime": "fixture", "storagePool": "default", "managementNetwork": "state-mgmt"}}]
            candidate["gateway"] = {"managementNetwork": gateway_network, "egressNetwork": "", "egressIPv4": "",
                                    "rootPool": "default", "databasePool": "default",
                                    "postgres": gateway_image("worker-guest", image, "library/postgres", "a"),
                                    "litellm": gateway_image("state-guest", state_image, "berriai/litellm", "b"),
                                    "credentialVersion": "fixture-v1", "ensureRunning": False}
            if startup:
                candidate["gateway"].update(ensureRunning=True,
                    postgres=pinned_image("docker.io", "library/postgres", "fixture-postgres",
                        "e80acae3f1109e8e4533618b594918936f2858c63afc7204c4773148a673add8",
                        "fa7e2700e906190f900a3c9d47e87f9032cfa38b60d9ac25129a357f85c2da8c",
                        "3b606cf15940ee693400e97b22654e8507a945a7306b96a2e1fd75fbf88295f3"),
                    litellm=pinned_image("ghcr.io", "berriai/litellm", "fixture-litellm",
                        "5e1c40a4f91cb13ae5161b30d09a9874a64d2556283ae766e86ec1edddb9af3e",
                        "afbb38125c0470eb081ff29762d6e2120b1cffeb16df4fb7db25569c44420c6b",
                        "34d7c1f2c6e12d9f7f7fb75963ee914873168ea5b0bab7b973c9d3937aca61ad"))
        candidate_path = f"{operator_dir}/candidate-{i}.json"
        save(candidate_path, candidate)
        machine.succeed(f"chown stateoperator {candidate_path}")
        grants.append({"peerSha256": fingerprint("promoter"), **binding, "environmentId": desc["id"],
                       "expectedId": "genesis", "candidateDigest": hashlib.sha256(compact(candidate).encode()).hexdigest()})
        for name in ("promoter", "member"):
            config = {**incus_config(), "stateServiceEndpoint": "https://${serviceIP}:8444",
                      "stateServiceSha256": fingerprint("state"), "configuredCandidateFile": candidate_path}
            path = f"{operator_dir}/{name}-{i}.json"
            compose(path, config, {**transport_files(name), "stateServiceCertificatePem": "state.crt"})
            machine.succeed(f"chown stateoperator {path}")
    save(private + "/promotion.json", {"apiVersion": "aginctus.dev/project-promotion-policy/v1alpha1", "grants": grants})

    save(private + "/execution.json", {"apiVersion": "aginctus.dev/project-execution-policy/v1alpha1", "grants": []})
    save(private + "/host.json", {"apiVersion": "aginctus.dev/workload-host-grant/v1alpha1", **binding,
                                 "environmentId": descriptors[0]["id"], "workloadId": "worker", "instance": "selected-worker",
                                 "pool": "default", "bridge": "state-mgmt", "bridgeSocket": "${bridgeSocket}", "ipv4Address": "${incusIP}/24",
                                 "ipv4Nat": False, "ipv4Routing": False, "ipv4DhcpGateway": "none", "ipv6Address": "none"})
    machine.succeed(f"install -m 0644 {private}/host.json ${hostGrant}")
    machine.fail("runuser -u stateoperator -- ${cli}/bin/aginctus internal workload-bridge-observe ${hostGrant}")
    machine.succeed("incus storage volume create default environment-accepted-data --project ${protectedProject}"
                    " user.aginctus.managed=true user.aginctus.resource=project-state-volume user.aginctus.logical-project=${project}")
    machine.fail("incus storage volume show default environment-accepted-data --project foreign-environment")
    guest = "timeout 30 incus exec environment-state-service --project ${protectedProject} --disable-stdin --"
    owner = guest + " runuser -u aginctusproject --"

    def provision():
        machine.succeed("incus init state-guest environment-state-service --project ${protectedProject} --storage default --network state-mgmt"
                        " -c user.aginctus.managed=true -c user.aginctus.resource=project-state-service -c user.aginctus.logical-project=${project}", timeout=180)
        machine.succeed("incus config device add environment-state-service accepted-data disk pool=default"
                        " source=environment-accepted-data path=${mount} --project ${protectedProject}")
        # Admin-side attachment observation is separate from in-guest mount checks.
        attachment = ("${cli}/bin/aginctus internal project-state-attachment"
                      " --project ${protectedProject} --logical-project ${project} --instance environment-state-service"
                      " --pool default --volume environment-accepted-data --device accepted-data"
                      " --mount-path ${mount} --network state-mgmt")
        wrong_pin = "sha256:" + ("0" * 64 if binding["serverId"] != "sha256:" + "0" * 64 else "1" * 64)
        machine.fail(f"{attachment} --server-id {wrong_pin}")
        machine.succeed(f"{attachment} --server-id {binding['serverId']}")
        machine.succeed("incus start environment-state-service --project ${protectedProject}", timeout=180)
        machine.wait_until_succeeds(guest + " id aginctusproject", timeout=120)
        machine.succeed(guest + " install -d -m 0755 /etc/aginctus /run/aginctus")
        for name, dest, uid, mode in (
            ("bootstrap", "/etc/aginctus/project-state-bootstrap.json", 0, "0644"),
            ("promotion", "/etc/aginctus/promotion.json", 0, "0644"),
            ("execution", "/etc/aginctus/execution.json", 0, "0644"),
            ("incus", "/run/aginctus/incus.json", ${toString serviceUID}, "0600"),
            ("state", "/run/aginctus/state.json", ${toString serviceUID}, "0600"),
        ):
            machine.succeed(f"incus file push {private}/{name}.json environment-state-service{dest}"
                            f" --project ${protectedProject} --uid {uid} --gid {uid} --mode {mode}")
        machine.succeed(guest + " chown aginctusproject:aginctusproject ${mount}", guest + " chmod 0700 ${mount}")
        machine.succeed(guest + " test ! -e /var/lib/incus/unix.socket")

    def state_command(i, role, args):
        return (f"timeout 75 runuser -u stateoperator -- env AGINCTUS_RESTRICTED_READ_CONFIG={operator_dir}/{role}-{i}.json"
                f" ${cli}/bin/aginctus --incus-project ${project} --environment {descriptors[i]['id']} state {args} -o json")

    def status(i, role="promoter"):
        return json.loads(machine.succeed(state_command(i, role, "show")))

    def start_service():
        machine.succeed(guest + " systemctl start aginctus-project-state.service")
        machine.wait_until_succeeds(state_command(0, "member", "show"), timeout=60)

    provision()
    # Exercise the actual logical peer against existing protected data-plane objects.
    # No protected-project certificate is installed for any fixture peer.
    for peer in ("service", "promoter", "member"):
        for resource in ("instances/environment-state-service", "storage-pools/default/volumes/custom/environment-accepted-data"):
            path = shlex.quote(f"https://${incusIP}:8443/1.0/{resource}?project=${protectedProject}")
            query = (f"curl -sS --max-time 10 --cacert {private}/incus.crt --cert {private}/{peer}.crt"
                     f" --key {private}/{peer}.key --output /dev/null --write-out '%{{http_code}}' {path}")
            assert machine.succeed(query).strip() == "403", "protected resource API must deny logical peer"
    machine.fail(guest + " systemctl is-active --quiet aginctus-project-state.service")
    machine.fail(guest + " ${cli}/bin/aginctus serve project-state bootstrap")
    assert machine.succeed(owner + " ${cli}/bin/aginctus serve project-state bootstrap").strip() == "initialized"
    start_service()
    assert not status(0, "member")["hasAccepted"], "bootstrap published an accepted revision"
    # Same project membership and working mTLS reads are not a promoter grant.
    machine.fail(state_command(0, "member", "promote --expect genesis"))
    assert not status(0)["hasAccepted"]
    revisions = [json.loads(machine.succeed(state_command(i, "promoter", "promote --expect genesis"))) for i in range(2)]
    assert all(r["generation"] == 1 for r in revisions)
    assert revisions[0]["id"] != revisions[1]["id"]
    with subtest("installed protected gateway preview or startup"):
        gateway_grant = {"apiVersion": "aginctus.dev/protected-gateway-grant/v1alpha1", **binding,
                         "environmentId": gateway_env, "revisionId": revisions[1]["id"], "protectedProject": gateway_project}
        grant_file = private + "/gateway-grant.json"
        root_reads = private + "/gateway-reader.json"
        machine.succeed(f"install -m 0600 {operator_dir}/member-1.json {root_reads}")
        preview = f"${cli}/bin/aginctus internal gateway-protected-preview {grant_file} {root_reads}"
        save(grant_file, gateway_grant)
        if startup:
            gateway_dir = f"/var/lib/aginctus/protected-gateway/{gateway_project}/{gateway_env}"
            machine.succeed(f"install -d -m 0700 {gateway_dir}")
            gateway_ops = ("provision", "deliver", "start", "inspect")
            save(private + "/gateway-execution.json", {"apiVersion": "aginctus.dev/project-execution-policy/v1alpha1", "grants": [
                {"peerSha256": fingerprint("member"), **binding, "environmentId": gateway_env,
                 "revisionId": revisions[1]["id"], "workloadId": "gateway-credentials", "operation": f"gateway-{op}"}
                for op in gateway_ops]})
            machine.succeed(f"incus file push {private}/gateway-execution.json environment-state-service/etc/aginctus/execution.json"
                            " --project ${protectedProject} --uid 0 --gid 0 --mode 0644")
            command = "${cli}/bin/aginctus internal gateway-protected-"
            args = f" {grant_file} {root_reads}"
            provisioned = json.loads(machine.succeed(command + "provision" + args, timeout=700))
            assert len(provisioned["result"]["native"]["effects"]) == 7
            repeated = json.loads(machine.succeed(command + "provision" + args, timeout=120))
            assert not repeated["result"]["native"]["effects"]
            machine.succeed(command + "stage-runtime" + args, timeout=180)
            # Close public DNS/HTTPS egress for the whole disposable VM after
            # staging. Trace network destinations in the installed command
            # process tree with string payloads suppressed.
            machine.succeed("nft add table inet gateway_offline")
            for chain in ("output", "forward"):
                machine.succeed(f"nft 'add chain inet gateway_offline {chain} {{ type filter hook {chain} priority -10; policy accept; }}'")
                for protocol, ports in (("tcp", "{ 53, 443 }"), ("udp", "53")):
                    machine.succeed(f"nft 'add rule inet gateway_offline {chain} oifname eth0 {protocol} dport {ports} counter reject'")
            command = f"strace -f -qq -s 0 -e trace=connect,sendto -A -o {private}/gateway-connect.trace " + command
            machine.succeed(f"incus list {gateway_scope} --format json | jq -e 'length == 2 and all(.[]; .status == \"Stopped\")'")
            machine.succeed(f"incus storage volume get default {volume} user.aginctus.environment-id {gateway_scope} | grep -Fx {gateway_env}")
            machine.fail(f"incus storage volume show default {volume} --project ${project}")
            # The canonical credential source is constructed privately inside the VM.
            machine.succeed(f"umask 077; for key in postgresPassword masterKey saltKey; do"
                            f" (printf sk-; openssl rand -hex 32 | tr -d '\\n') >{private}/$key; done")
            shape = {"apiVersion": "aginctus.dev/protected-gateway-credentials/v1alpha1", "grant": gateway_grant,
                     "version": "fixture-v1", "postgresPassword": "", "masterKey": "", "saltKey": ""}
            secret_files = {key: key for key in ("postgresPassword", "masterKey", "saltKey")}
            compose(gateway_dir + "/credentials.json", {**shape, "version": "wrong-version"}, secret_files)
            machine.fail(command + "publish" + args + f" >{private}/publisher-denial 2>&1")
            compose(gateway_dir + "/credentials.json", shape, secret_files)
            save(grant_file, {**gateway_grant, "revisionId": revisions[0]["id"]})
            machine.fail(command + "publish" + args)
            save(grant_file, gateway_grant)
            publish_status, _ = machine.execute(command + "publish" + args + f" >{private}/publisher-result 2>{private}/publisher-error", timeout=180)
            for guest_name in (pg, llm):
                machine.succeed(f"incus config show {guest_name} {gateway_scope} >{private}/{guest_name}-config")
            for key in secret_files:
                machine.succeed(f"if grep -Flf {private}/{key} {private}/publisher-* {private}/*-config >/dev/null; then exit 1; else test $? -eq 1; fi")
            if publish_status != 0:
                raise AssertionError(machine.succeed(f"cat {private}/publisher-error"))
            published = json.loads(machine.succeed(f"cat {private}/publisher-result"))
            assert published["receipt"]["verified"] and published["receipt"]["version"] == "fixture-v1"
            # An unrelated unrestricted project precludes a private bridge proof.
            machine.fail(command + "start" + args)
            machine.succeed("incus project delete foreign-environment")
            start_status, start_result = machine.execute(command + "start" + args, timeout=200)
            if start_status != 0:
                # Bounded, secret-safe diagnosis inside the disposable VM only.
                # Only fixed labels and exit codes are printed; never the payload.
                print(start_result, file=sys.stderr)
                machine.succeed(f"incus list {gateway_scope} --format json | jq -c '[.[] | {{name, status}}]' >{private}/states.json")
                print(machine.succeed(f"cat {private}/states.json"), file=sys.stderr)
                for probe, label in (
                    (f"incus exec {pg} {gateway_scope} -- getent hosts {pg}", "postgres name resolves in postgres"),
                    (f"incus exec {llm} {gateway_scope} -- getent hosts {pg}", "postgres name resolves in litellm"),
                    (f"incus exec {llm} {gateway_scope} -- test -d /run/aginctus/gateway", "credential directory present"),
                    (f"incus exec {llm} {gateway_scope} -- test -f /proc/1/cmdline", "litellm guest running"),
                    (f"incus exec {pg} {gateway_scope} -- test -f /run/aginctus/gateway/postgres.pgpass", "postgres password file present"),
                ):
                    code, _ = machine.execute(probe)
                    print(f"{label}: exit {code}", file=sys.stderr)
                # Reproduce the LiteLLM launch in the disposable guest with the
                # output captured to a private file, never to the driver log.
                machine.succeed(f"incus file pull {llm}/run/aginctus/gateway/litellm-bootstrap.py {private}/bootstrap-debug.py {gateway_scope}")
                machine.succeed(f"sed -i 's@os.open(\"/dev/null\", os.O_RDWR | os.O_NOFOLLOW)@os.open(\"/tmp/litellm-debug\", os.O_RDWR | os.O_CREAT | os.O_NOFOLLOW, 0o600)@' {private}/bootstrap-debug.py")
                machine.succeed(f"incus file push {private}/bootstrap-debug.py {llm}/tmp/bootstrap-debug.py {gateway_scope} --uid 0 --gid 0 --mode 0500")
                machine.succeed(f"incus config set {llm} oci.entrypoint '/app/.venv/bin/python -I -S /tmp/bootstrap-debug.py {pg}' {gateway_scope}")
                machine.execute(f"incus start {llm} {gateway_scope}")
                machine.execute("sleep 30")
                code, _ = machine.execute(f"incus file pull {llm}/tmp/litellm-debug {private}/litellm-debug {gateway_scope}")
                if code == 0:
                    size = machine.succeed(f"wc -c <{private}/litellm-debug").strip()
                    print(f"litellm capture bytes: {size}", file=sys.stderr)
                    for label, pattern in (("database network", "P1001|could not translate host|database server at|Name or service not known"),
                                           ("database auth", "P1000|authentication failed"), ("prisma binaries", "binaries.prisma|prisma.*binary|schema.engine"),
                                           ("runtime option", "No such option|Invalid value"), ("import", "ModuleNotFoundError|ImportError"),
                                           ("local artifact", "Permission denied|FileNotFoundError|No such file")):
                        test, _ = machine.execute(f"grep -iEq {shlex.quote(pattern)} {private}/litellm-debug")
                        if test == 0:
                            print(f"litellm capture class: {label}", file=sys.stderr)
                raise AssertionError("installed startup failed")
            first_start = json.loads(start_result)
            assert first_start["result"]["started"] == [pg, llm]
            assert first_start["result"]["ready"] == [pg, llm]
            repeat_start = json.loads(machine.succeed(command + "start" + args, timeout=320))
            assert not repeat_start["result"].get("started") and repeat_start["result"]["ready"] == [pg, llm]
            with subtest("register a synthetic model through installed gateway administration"):
                machine.succeed(f"umask 077; (printf sk-; openssl rand -hex 32 | tr -d '\\n') >{private}/provider-key")
                register = command + "model-register" + args + f" fixture-model openai/gpt-4o {private}/provider-key"
                machine.fail(register)  # No separate model administration grant.
                model_grant = {"peerSha256": fingerprint("member"), **binding, "environmentId": gateway_env,
                               "revisionId": revisions[1]["id"], "workloadId": "gateway-credentials", "operation": "gateway-model-register"}
                machine.succeed(f"jq --argjson grant {shlex.quote(compact(model_grant))} '.grants += [$grant]' {private}/gateway-execution.json >{private}/gateway-model-policy.json",
                                f"incus file push {private}/gateway-model-policy.json environment-state-service/etc/aginctus/execution.json --project ${protectedProject} --uid 0 --gid 0 --mode 0644")
                assert json.loads(machine.succeed(register, timeout=180))["verified"]
                key_grants = [{**model_grant, "operation": op} for op in ("gateway-key-issue", "gateway-key-revoke")]
                machine.succeed(f"jq --argjson grants {shlex.quote(compact(key_grants))} '.grants += $grants' {private}/gateway-model-policy.json >{private}/gateway-key-policy.json",
                                f"incus file push {private}/gateway-key-policy.json environment-state-service/etc/aginctus/execution.json --project ${protectedProject} --uid 0 --gid 0 --mode 0644")
                issue = command + "key-issue" + args
                machine.fail(issue + " unselected fixture-model")
                issued = json.loads(machine.succeed(issue + " gateway-client fixture-model", timeout=180))
                assert issued["verified"] and issued["keyAlias"].startswith("aginctus-")
                revoke = command + "key-revoke" + args + " gateway-client fixture-model " + shlex.quote(issued["keyAlias"])
                key_record = f"{gateway_dir}/gateway-client-{issued['keyAlias']}-key.json"
                machine.succeed(f"umask 077; jq -er .key {key_record} >{private}/workload-key",
                                f"incus query '/1.0/operations?recursion=1' >{private}/admin-operations.json",
                                f"journalctl -u incus.service --no-pager >{private}/admin-incus.log")
                machine.succeed(f"incus file push {private}/workload-key {llm}/tmp/scoped-key {gateway_scope} --uid 0 --gid 0 --mode 0600")
                key_info = ("import http.client,json,urllib.parse\n"
                            "master=open('/run/aginctus/gateway/master-key').read().strip()\n"
                            "key=open('/tmp/scoped-key').read().strip()\n"
                            "c=http.client.HTTPConnection('127.0.0.1',4000,timeout=15)\n"
                            "c.request('GET','/key/info?key='+urllib.parse.quote(key),headers={'Authorization':'Bearer '+master})\n"
                            "r=c.getresponse(); assert r.status==200\n"
                            "info=json.loads(r.read())['info']\n"
                            "print(json.dumps({k:info.get(k) for k in ['models','max_budget','max_parallel_requests','rpm_limit','allowed_routes']}))\n")
                limits = json.loads(machine.succeed(f"incus exec {llm} {gateway_scope} -- /app/.venv/bin/python -I -S -c " + shlex.quote(key_info)))
                assert limits["models"] == ["fixture-model"] and limits["max_budget"] == 1, limits
                assert limits["max_parallel_requests"] == 1 and limits["rpm_limit"] == 5, limits
                assert limits["allowed_routes"] == ["llm_api_routes", "/v1/models"], limits
                machine.succeed(f"incus exec {llm} {gateway_scope} -- rm /tmp/scoped-key")
                server = ("from http.server import BaseHTTPRequestHandler,HTTPServer\n"
                          "class H(BaseHTTPRequestHandler):\n"
                          " def do_POST(self):\n"
                          "  open('/run/state-test/provider-probe-hit','w').write('hit')\n"
                          "  self.send_response(200); self.end_headers(); self.wfile.write(b'{}')\n"
                          " def log_message(self,*args): pass\n"
                          "HTTPServer(('10.89.38.1',19090),H).serve_forever()\n")
                machine.succeed(f"printf '%s' {shlex.quote(server)} >{private}/provider-probe.py",
                                f"${pkgs.python3}/bin/python3 {private}/provider-probe.py >{private}/provider-probe.log 2>&1 & echo $! >{private}/provider-probe.pid")
                machine.wait_until_succeeds("ss -lnt | grep -F '10.89.38.1:19090'", timeout=20)
                probe = "import urllib.request; urllib.request.urlopen(urllib.request.Request('http://10.89.38.1:19090/control', data=b'probe'), timeout=5).read()"
                machine.succeed(f"incus exec {llm} {gateway_scope} -- /app/.venv/bin/python -I -S -c " + shlex.quote(probe),
                                f"test -e {private}/provider-probe-hit", f"rm {private}/provider-probe-hit")
                llm_ip = machine.succeed(f"incus list {llm} {gateway_scope} --format json | jq -er '.[0].state.network.eth0.addresses[] | select(.family == \"inet\") | .address'").strip()
                machine.succeed(f"umask 077; jq -r '\"header = \\\"Authorization: Bearer \" + .key + \"\\\"\"' {key_record} >{private}/workload-curl.conf")
                _, discovery = machine.execute(f"curl --max-time 20 -sS -o /dev/null -w '%{{http_code}}' -K {private}/workload-curl.conf http://{llm_ip}:4000/v1/models")
                assert discovery == "200", discovery
                for override in ({"api_base": "http://10.89.38.1:19090/v1"},
                                 {"api_base": "http://10.89.38.1:19090/v1", "api_key": "synthetic-override"}):
                    attack = {"model": "fixture-model", "input": "probe", **override}
                    curl_status, http_code = machine.execute(f"curl --max-time 30 -sS -o /dev/null -w '%{{http_code}}' -K {private}/workload-curl.conf -H 'Content-Type: application/json' --data-binary {shlex.quote(compact(attack))} http://{llm_ip}:4000/v1/responses")
                    assert curl_status == 0 and http_code in ("401", "403"), (curl_status, http_code)
                    machine.fail(f"test -e {private}/provider-probe-hit")
                machine.succeed(f"kill $(cat {private}/provider-probe.pid)")
                for secret in ("provider-key", "workload-key", "masterKey"):
                    machine.succeed(f"if grep -Flf {private}/{secret} {private}/admin-operations.json {private}/admin-incus.log {private}/gateway-connect.trace >/dev/null; then exit 1; else test $? -eq 1; fi")
                machine.succeed(f"incus file push {private}/gateway-model-policy.json environment-state-service/etc/aginctus/execution.json --project ${protectedProject} --uid 0 --gid 0 --mode 0644")
                machine.fail(revoke)
            incarnations = [machine.succeed(f"incus list {name} {gateway_scope} --format json | jq -er '.[0].created_at'").strip()
                            for name in (pg, llm)]
            stop = command + "stop" + args
            stop_args = " " + " ".join(map(shlex.quote, incarnations))
            machine.fail(stop + stop_args)
            stop_grant = {"peerSha256": fingerprint("member"), **binding, "environmentId": gateway_env,
                          "revisionId": revisions[1]["id"], "workloadId": "gateway-credentials", "operation": "gateway-stop"}
            machine.succeed(f"jq --argjson grant {shlex.quote(compact(stop_grant))} '.grants += [$grant]'"
                            f" {private}/gateway-execution.json >{private}/gateway-stop-policy.json",
                            f"incus file push {private}/gateway-stop-policy.json environment-state-service/etc/aginctus/execution.json"
                            " --project ${protectedProject} --uid 0 --gid 0 --mode 0644")
            machine.fail(stop + " 2000-01-01T00:00:00Z " + shlex.quote(incarnations[1]))
            sql = (f"incus exec {pg} {gateway_scope} --disable-stdin -- env PGPASSFILE=/run/aginctus/gateway/postgres.pgpass"
                   " psql -X -w -v ON_ERROR_STOP=1 -d 'host=127.0.0.1 user=litellm dbname=litellm require_auth=scram-sha-256' -tAc ")
            machine.succeed(sql + shlex.quote("CREATE TABLE wave1_retention (value integer); INSERT INTO wave1_retention VALUES (42)"))
            # Promote an unrelated name change, independently authorize the
            # successor and preserve the original envelope and evidence.
            previous = revisions[1]
            parent_candidate = json.loads(machine.succeed(f"cat {operator_dir}/candidate-1.json"))
            save(private + "/gateway-parent-revision.json", previous)
            save(private + "/gateway-parent-candidate.json", parent_candidate)
            next_candidate = json.loads(compact(parent_candidate))
            next_candidate["environment"]["name"] = "testing-successor"
            next_candidate["selectedWorkloads"] = []  # Historical keys remain revocable after deselection.
            next_candidate["workloads"] = []
            save(f"{operator_dir}/candidate-1.json", next_candidate)
            machine.succeed(f"chown stateoperator {operator_dir}/candidate-1.json")
            save(private + "/gateway-promotion.json", {"apiVersion": "aginctus.dev/project-promotion-policy/v1alpha1",
                 "grants": [{**grants[1], "expectedId": previous["id"], "candidateDigest": hashlib.sha256(compact(next_candidate).encode()).hexdigest()}]})
            machine.succeed(f"incus file push {private}/gateway-promotion.json environment-state-service/etc/aginctus/promotion.json --project ${protectedProject} --uid 0 --gid 0 --mode 0644")
            revisions[1] = json.loads(machine.succeed(state_command(1, "promoter", "promote --expect " + previous["id"])))
            assert revisions[1]["parentId"] == previous["id"]
            historical = machine.succeed(f"sha256sum {gateway_dir}/delivery.json {gateway_dir}/{previous['id']}-*-runtime.json")
            carry = command + "carry-forward" + args + f" {private}/gateway-parent-revision.json {private}/gateway-parent-candidate.json"
            successor_grant = {**gateway_grant, "revisionId": revisions[1]["id"]}
            save(grant_file, successor_grant)
            compose(gateway_dir + "/credentials.json", {**shape, "grant": successor_grant}, secret_files)
            machine.fail(carry)  # Predecessor grants do not authorize the successor.
            successor_policy = [{"peerSha256": fingerprint("member"), **binding, "environmentId": gateway_env,
                                 "revisionId": revisions[1]["id"], "workloadId": "gateway-credentials", "operation": f"gateway-{op}"}
                                for op in ("carry-forward", "start", "stop", "deliver", "inspect")]
            save(private + "/gateway-successor-policy.json", {"apiVersion": "aginctus.dev/project-execution-policy/v1alpha1", "grants": successor_policy})
            machine.succeed(f"incus file push {private}/gateway-successor-policy.json environment-state-service/etc/aginctus/execution.json --project ${protectedProject} --uid 0 --gid 0 --mode 0644")
            save(private + "/gateway-wrong-parent.json", revisions[0])
            machine.fail(command + "carry-forward" + args + f" {private}/gateway-wrong-parent.json {private}/gateway-parent-candidate.json")
            changed_parent = json.loads(compact(parent_candidate))
            changed_parent["gateway"]["credentialVersion"] = "wrong-version"
            save(private + "/gateway-wrong-candidate.json", changed_parent)
            machine.fail(command + "carry-forward" + args + f" {private}/gateway-parent-revision.json {private}/gateway-wrong-candidate.json")
            compose(gateway_dir + "/credentials.json", {**shape, "grant": successor_grant}, {**secret_files, "masterKey": "saltKey"})
            machine.fail(carry)  # Independently bound values must match guest files.
            compose(gateway_dir + "/credentials.json", {**shape, "grant": successor_grant}, secret_files)
            conflicting = f"{gateway_dir}/{revisions[1]['id']}-postgres.json"
            machine.succeed(f"cp {gateway_dir}/{previous['id']}-postgres.json {conflicting}")
            machine.fail(carry)  # A conflicting successor record is not overwritten.
            machine.succeed(f"cmp {gateway_dir}/{previous['id']}-postgres.json {conflicting}", f"rm {conflicting}")
            assert json.loads(machine.succeed(carry, timeout=180))["carriedForward"]
            assert json.loads(machine.succeed(carry, timeout=180))["carriedForward"]
            successor_policy.append({**model_grant, "revisionId": revisions[1]["id"], "operation": "gateway-key-revoke"})
            save(private + "/gateway-successor-policy.json", {"apiVersion": "aginctus.dev/project-execution-policy/v1alpha1", "grants": successor_policy})
            machine.succeed(f"incus file push {private}/gateway-successor-policy.json environment-state-service/etc/aginctus/execution.json --project ${protectedProject} --uid 0 --gid 0 --mode 0644")
            assert json.loads(machine.succeed(revoke, timeout=180))["verified"]
            machine.succeed(f"test -f {key_record}.revoked")
            assert not json.loads(machine.succeed(command + "start" + args, timeout=320))["result"].get("started")
            assert machine.succeed(sql + shlex.quote("SELECT value FROM wave1_retention")).strip() == "42"
            assert machine.succeed(f"sha256sum {gateway_dir}/delivery.json {gateway_dir}/{previous['id']}-*-runtime.json") == historical
            assert [machine.succeed(f"incus list {name} {gateway_scope} --format json | jq -er '.[0].created_at'").strip() for name in (pg, llm)] == incarnations
            gateway_grant = successor_grant
            stop_grant = {**stop_grant, "revisionId": revisions[1]["id"]}
            machine.succeed(f"cp {private}/gateway-successor-policy.json {private}/gateway-stop-policy.json")
            stopped_pair = json.loads(machine.succeed(stop + stop_args, timeout=150))
            assert stopped_pair["result"]["changed"] == [llm, pg]
            assert not json.loads(machine.succeed(stop + stop_args))["result"].get("changed")
            # A stopped guest keeps no runtime files, so the publisher re-stages
            # the same verified material before the authorized restart.
            retained, _ = machine.execute(f"incus file pull {pg}/run/aginctus/gateway/postgres-password {private}/pgpass-after-stop {gateway_scope}")
            print(f"runtime credential file retained after stop: {retained == 0}", file=sys.stderr)
            republished = json.loads(machine.succeed(command + "publish" + args, timeout=180))
            assert republished["receipt"]["verified"]
            assert json.loads(machine.succeed(command + "start" + args, timeout=320))["result"]["ready"] == [pg, llm]
            assert machine.succeed(sql + shlex.quote("SELECT value FROM wave1_retention")).strip() == "42"
            # The installed commands have no reason to resolve or connect to
            # any registry. The daemon and guest processes are not covered by
            # this process trace; their external access is separately blocked.
            machine.fail(f"grep -E 'sin6?_port=htons\\((53|443)\\)' {private}/gateway-connect.trace")
        observed = json.loads(machine.succeed(preview))
        assert observed["revision"] == revisions[1] and observed["physical"] == {**binding, "project": gateway_project}
        assert observed["databasePresent"] and not observed["writerPin"] and observed["runtime"] == "gated"
        assert observed["imageProvenance"] == "not-verified"
        assert [(i["name"], i["status"]) for i in observed["instances"]] == [(pg, "compatible"), (llm, "compatible")]
        for wrong in ({"revisionId": revisions[0]["id"]}, {"protectedProject": "foreign-environment"}, {"serverId": "sha256:" + "0" * 64}):
            save(grant_file, {**gateway_grant, **wrong})
            machine.fail(preview)
        save(grant_file, gateway_grant)
        machine.succeed(f"chmod 0666 {grant_file}")
        machine.fail(preview)
        machine.succeed(f"chmod 0600 {grant_file}", f"incus config device add {llm} unexpected disk pool=default source={volume} path=/extra {gateway_scope}")
        machine.fail(preview)
        machine.succeed(f"incus config device remove {llm} unexpected {gateway_scope}")
        assert json.loads(machine.succeed(preview)) == observed
        if startup:
            identities = {}
            for role, name in (("postgres", pg), ("litellm", llm)):
                detail = json.loads(machine.succeed(f"incus query '/1.0/instances/{name}?project={gateway_project}'"))
                identities[role] = (detail["config"]["volatile.uuid"], detail["created_at"])
            remove = command + "remove" + args
            def removal(role, identity=None, discard=True):
                uuid, created = identity or identities[role]
                return remove + " " + " ".join(map(shlex.quote, (role, uuid, created))) + (" --discard-root" if discard else "")
            # Existing stop authority does not authorize removal.
            machine.fail(removal("litellm"))
            rm_llm = {**stop_grant, "operation": "gateway-remove-litellm"}
            rm_pg = {**stop_grant, "operation": "gateway-remove-postgres"}
            machine.succeed(f"jq --argjson grant {shlex.quote(compact(rm_llm))} '.grants += [$grant]' {private}/gateway-stop-policy.json >{private}/gateway-remove-policy.json",
                            f"incus file push {private}/gateway-remove-policy.json environment-state-service/etc/aginctus/execution.json --project ${protectedProject} --uid 0 --gid 0 --mode 0644")
            machine.fail(removal("litellm"))  # Running root cannot be removed.
            machine.fail(removal("postgres"))  # Distinct service grant required.
            machine.succeed(stop + stop_args, timeout=150)
            machine.succeed(f"jq --argjson grant {shlex.quote(compact(rm_pg))} '.grants += [$grant]' {private}/gateway-remove-policy.json >{private}/gateway-remove-both.json",
                            f"incus file push {private}/gateway-remove-both.json environment-state-service/etc/aginctus/execution.json --project ${protectedProject} --uid 0 --gid 0 --mode 0644")
            machine.fail(removal("postgres"))  # LiteLLM must be absent first, even with both grants.
            machine.succeed(f"incus file push {private}/gateway-remove-policy.json environment-state-service/etc/aginctus/execution.json --project ${protectedProject} --uid 0 --gid 0 --mode 0644")
            machine.fail(removal("litellm", ("00000000-0000-4000-8000-000000000000", identities["litellm"][1])))
            machine.fail(removal("litellm", (identities["litellm"][0], "2000-01-01T00:00:00Z")))
            machine.fail(removal("litellm", discard=False))
            machine.succeed(f"incus project set {gateway_project} restricted.snapshots=allow")
            machine.succeed(f"incus snapshot create {llm} protected-snapshot {gateway_scope}")
            machine.succeed(f"incus project unset {gateway_project} restricted.snapshots")
            machine.fail(removal("litellm"))
            machine.succeed(f"incus project set {gateway_project} restricted.snapshots=allow")
            machine.succeed(f"incus snapshot delete {llm} protected-snapshot {gateway_scope}")
            machine.succeed(f"incus project unset {gateway_project} restricted.snapshots")
            removed_llm = json.loads(machine.succeed(removal("litellm"), timeout=180))
            assert removed_llm["result"]["absent"] and removed_llm["result"]["databaseVolumeRetained"]
            machine.fail(f"incus info {llm} {gateway_scope}")
            machine.fail(removal("postgres"))
            machine.succeed(f"jq --argjson grant {shlex.quote(compact(rm_pg))} '.grants += [$grant]' {private}/gateway-remove-policy.json >{private}/gateway-remove-both.json",
                            f"incus file push {private}/gateway-remove-both.json environment-state-service/etc/aginctus/execution.json --project ${protectedProject} --uid 0 --gid 0 --mode 0644")
            removed_pg = json.loads(machine.succeed(removal("postgres"), timeout=180))
            assert removed_pg["result"]["absent"] and removed_pg["result"]["databaseVolumeRetained"]
            machine.fail(f"incus info {pg} {gateway_scope}")
            machine.succeed(f"incus storage volume show default {volume} {gateway_scope}")
            machine.fail(command + "publish" + args)  # Old receipt cannot authorize recreation.
            with subtest("explicit full-pair reinstantiation"):
                volume_at = machine.succeed(f"incus query '/1.0/storage-pools/default/volumes/custom/{volume}?project={gateway_project}' | jq -er '.created_at'").strip()
                republish = command + "republish" + args
                def republish_args(old, new, vol=volume_at):
                    return " " + " ".join(map(shlex.quote, [*old, *new, vol])) + " --confirm-reinstantiation"
                machine.fail(republish + republish_args(incarnations, incarnations))
                successor_policy += [{**stop_grant, "operation": op} for op in ("gateway-provision", "gateway-republish", "gateway-remove-litellm", "gateway-remove-postgres")]
                save(private + "/gateway-reinstantiation-policy.json", {"apiVersion": "aginctus.dev/project-execution-policy/v1alpha1", "grants": successor_policy})
                machine.succeed(f"incus file push {private}/gateway-reinstantiation-policy.json environment-state-service/etc/aginctus/execution.json --project ${protectedProject} --uid 0 --gid 0 --mode 0644")
                before_receipts = machine.succeed(f"sha256sum {gateway_dir}/delivery.json {gateway_dir}/{revisions[1]['id']}-delivery.json")
                for cycle in range(2):
                    created = json.loads(machine.succeed(command + "provision" + args, timeout=180))
                    actions = [effect["effect"]["action"] for effect in created["result"]["native"]["effects"]]
                    assert actions == ["create", "create"], actions
                    new = [machine.succeed(f"incus list {name} {gateway_scope} --format json | jq -er '.[0].created_at'").strip() for name in (pg, llm)]
                    assert new[0] != incarnations[0] and new[1] != incarnations[1]
                    machine.fail(carry)  # Predecessor evidence cannot adopt replaced guests.
                    machine.fail(command + "publish" + args)  # Stale delivery is never adopted.
                    save(private + "/gateway-no-republish.json", {"apiVersion": "aginctus.dev/project-execution-policy/v1alpha1", "grants": [entry for entry in successor_policy if entry["operation"] != "gateway-republish"]})
                    machine.succeed(f"incus file push {private}/gateway-no-republish.json environment-state-service/etc/aginctus/execution.json --project ${protectedProject} --uid 0 --gid 0 --mode 0644")
                    machine.fail(republish + republish_args(incarnations, new))
                    machine.succeed(f"incus file push {private}/gateway-reinstantiation-policy.json environment-state-service/etc/aginctus/execution.json --project ${protectedProject} --uid 0 --gid 0 --mode 0644")
                    machine.fail(republish + republish_args(incarnations, new, "2000-01-01T00:00:00Z"))
                    machine.fail(republish + republish_args(["2000-01-01T00:00:00Z", incarnations[1]], new))
                    machine.fail(republish + republish_args(incarnations, [incarnations[0], new[1]]))
                    machine.succeed(f"incus storage volume set default {volume} user.aginctus.environment-id=11111111-1111-4111-8111-111111111111 {gateway_scope}")
                    machine.fail(republish + republish_args(incarnations, new))  # Foreign storage is never adopted.
                    machine.succeed(f"incus storage volume set default {volume} user.aginctus.environment-id={gateway_env} {gateway_scope}")
                    receipt = json.loads(machine.succeed(republish + republish_args(incarnations, new), timeout=180))["receipt"]
                    assert receipt["verified"]
                    assert json.loads(machine.succeed(republish + republish_args(incarnations, new), timeout=180))["receipt"] == receipt
                    assert json.loads(machine.succeed(command + "start" + args, timeout=320))["result"]["ready"] == [pg, llm]
                    assert machine.succeed(sql + shlex.quote("SELECT value FROM wave1_retention")).strip() == "42"
                    assert machine.succeed(f"incus query '/1.0/storage-pools/default/volumes/custom/{volume}?project={gateway_project}' | jq -er '.created_at'").strip() == volume_at
                    assert machine.succeed(f"sha256sum {gateway_dir}/delivery.json {gateway_dir}/{revisions[1]['id']}-delivery.json") == before_receipts
                    if cycle == 0:
                        identities = {}
                        for role, name in (("postgres", pg), ("litellm", llm)):
                            detail = json.loads(machine.succeed(f"incus query '/1.0/instances/{name}?project={gateway_project}'"))
                            identities[role] = (detail["config"]["volatile.uuid"], detail["created_at"])
                        machine.succeed(stop + " " + " ".join(map(shlex.quote, new)), timeout=150)
                        machine.succeed(removal("litellm"), timeout=180)
                        machine.succeed(removal("postgres"), timeout=180)
                        incarnations = new
                # Carry the currently selected per-incarnation receipt to a
                # further successor, keeping every earlier receipt immutable.
                predecessor = revisions[1]
                previous_candidate = next_candidate
                save(private + "/reinstated-parent-revision.json", predecessor)
                save(private + "/reinstated-parent-candidate.json", previous_candidate)
                next_candidate = json.loads(compact(previous_candidate))
                next_candidate["environment"]["name"] = "testing-successor-again"
                save(f"{operator_dir}/candidate-1.json", next_candidate)
                machine.succeed(f"chown stateoperator {operator_dir}/candidate-1.json")
                save(private + "/reinstated-promotion.json", {"apiVersion": "aginctus.dev/project-promotion-policy/v1alpha1",
                     "grants": [{**grants[1], "expectedId": predecessor["id"], "candidateDigest": hashlib.sha256(compact(next_candidate).encode()).hexdigest()}]})
                machine.succeed(f"incus file push {private}/reinstated-promotion.json environment-state-service/etc/aginctus/promotion.json --project ${protectedProject} --uid 0 --gid 0 --mode 0644")
                revisions[1] = json.loads(machine.succeed(state_command(1, "promoter", "promote --expect " + predecessor["id"])))
                receipts_before = machine.succeed(f"sha256sum {gateway_dir}/{predecessor['id']}-delivery*.json")
                gateway_grant = {**gateway_grant, "revisionId": revisions[1]["id"]}
                save(grant_file, gateway_grant)
                compose(gateway_dir + "/credentials.json", {**shape, "grant": gateway_grant}, secret_files)
                successor_policy = [{**entry, "revisionId": revisions[1]["id"]} for entry in successor_policy]
                save(private + "/reinstated-successor-policy.json", {"apiVersion": "aginctus.dev/project-execution-policy/v1alpha1", "grants": successor_policy})
                machine.succeed(f"incus file push {private}/reinstated-successor-policy.json environment-state-service/etc/aginctus/execution.json --project ${protectedProject} --uid 0 --gid 0 --mode 0644")
                carry_again = command + "carry-forward" + args + f" {private}/reinstated-parent-revision.json {private}/reinstated-parent-candidate.json"
                assert json.loads(machine.succeed(carry_again, timeout=180))["carriedForward"]
                assert json.loads(machine.succeed(carry_again, timeout=180))["carriedForward"]
                assert json.loads(machine.succeed(command + "start" + args, timeout=320))["result"]["ready"] == [pg, llm]
                assert machine.succeed(sql + shlex.quote("SELECT value FROM wave1_retention")).strip() == "42"
                assert machine.succeed(f"sha256sum {gateway_dir}/{predecessor['id']}-delivery*.json") == receipts_before
                machine.fail(f"grep -E 'sin6?_port=htons\\((53|443)\\)' {private}/gateway-connect.trace")
                with subtest("offline PostgreSQL password rotation"):
                    # The running pair is stopped before accepting the version-only
                    # successor. All secret bytes remain private to the test VM.
                    machine.succeed(stop + " " + " ".join(map(shlex.quote, new)), timeout=180)
                    rotation_parent = revisions[1]
                    save(private + "/rotation-parent-revision.json", rotation_parent)
                    save(private + "/rotation-parent-candidate.json", next_candidate)
                    machine.succeed(f"install -m 0600 {gateway_dir}/credentials.json {private}/rotation-previous.json")
                    rotation_candidate = json.loads(compact(next_candidate))
                    rotation_candidate["gateway"]["credentialVersion"] = "fixture-v2"
                    save(f"{operator_dir}/candidate-1.json", rotation_candidate)
                    machine.succeed(f"chown stateoperator {operator_dir}/candidate-1.json")
                    save(private + "/rotation-promotion.json", {"apiVersion": "aginctus.dev/project-promotion-policy/v1alpha1",
                         "grants": [{**grants[1], "expectedId": rotation_parent["id"], "candidateDigest": hashlib.sha256(compact(rotation_candidate).encode()).hexdigest()}]})
                    machine.succeed(f"incus file push {private}/rotation-promotion.json environment-state-service/etc/aginctus/promotion.json --project ${protectedProject} --uid 0 --gid 0 --mode 0644")
                    revisions[1] = json.loads(machine.succeed(state_command(1, "promoter", "promote --expect " + rotation_parent["id"])))
                    old_receipts = machine.succeed(f"sha256sum {gateway_dir}/{rotation_parent['id']}-delivery*.json")
                    gateway_grant = {**gateway_grant, "revisionId": revisions[1]["id"]}
                    save(grant_file, gateway_grant)
                    machine.succeed(f"umask 077; (printf sk-; openssl rand -hex 32 | tr -d '\\n') >{private}/newPostgresPassword")
                    new_files = {**secret_files, "postgresPassword": "newPostgresPassword"}
                    compose(gateway_dir + "/credentials.json", {**shape, "grant": gateway_grant, "version": "fixture-v2"}, new_files)
                    rotation_policy = [{**entry, "revisionId": revisions[1]["id"]} for entry in successor_policy]
                    save(private + "/rotation-no-grant.json", {"apiVersion": "aginctus.dev/project-execution-policy/v1alpha1", "grants": rotation_policy})
                    machine.succeed(f"incus file push {private}/rotation-no-grant.json environment-state-service/etc/aginctus/execution.json --project ${protectedProject} --uid 0 --gid 0 --mode 0644")
                    rotate = (command + "rotate-postgres" + args + f" {private}/rotation-parent-revision.json"
                              f" {private}/rotation-parent-candidate.json {private}/rotation-previous.json")
                    machine.fail(rotate + " " + shlex.quote(volume_at) + " --quiesced")
                    rotation_policy.append({**stop_grant, "revisionId": revisions[1]["id"], "operation": "gateway-rotate-postgres"})
                    save(private + "/rotation-policy.json", {"apiVersion": "aginctus.dev/project-execution-policy/v1alpha1", "grants": rotation_policy})
                    machine.succeed(f"incus file push {private}/rotation-policy.json environment-state-service/etc/aginctus/execution.json --project ${protectedProject} --uid 0 --gid 0 --mode 0644")
                    machine.fail(rotate + " 2000-01-01T00:00:00Z --quiesced")
                    compose(gateway_dir + "/credentials.json", {**shape, "grant": gateway_grant, "version": "stale"}, new_files)
                    machine.fail(rotate + " " + shlex.quote(volume_at) + " --quiesced")
                    machine.succeed(f"umask 077; (printf sk-; openssl rand -hex 32 | tr -d '\\n') >{private}/changedMaster")
                    compose(gateway_dir + "/credentials.json", {**shape, "grant": gateway_grant, "version": "fixture-v2"}, {**new_files, "masterKey": "changedMaster"})
                    machine.fail(rotate + " " + shlex.quote(volume_at) + " --quiesced")
                    compose(gateway_dir + "/credentials.json", {**shape, "grant": gateway_grant, "version": "fixture-v2"}, {**new_files, "saltKey": "changedMaster"})
                    machine.fail(rotate + " " + shlex.quote(volume_at) + " --quiesced")
                    compose(gateway_dir + "/credentials.json", {**shape, "grant": gateway_grant, "version": "fixture-v2"}, new_files)
                    machine.succeed(rotate + " " + shlex.quote(volume_at) + " --quiesced", timeout=320)
                    successor_policy = rotation_policy
                    machine.succeed(f"incus list {gateway_scope} --format json | jq -e 'length == 2 and all(.[]; .status == \"Stopped\")'")
                    machine.succeed(rotate + " " + shlex.quote(volume_at) + " --quiesced", timeout=180)
                    machine.succeed(f"incus query '/1.0/operations?recursion=1' >{private}/rotation-operations.json",
                                    f"journalctl -u incus.service --no-pager >{private}/rotation-incus.log")
                    for secret in ("postgresPassword", "newPostgresPassword", "masterKey", "saltKey"):
                        machine.succeed(f"if grep -Flf {private}/{secret} {private}/rotation-operations.json {private}/rotation-incus.log {private}/gateway-connect.trace >/dev/null; then exit 1; else test $? -eq 1; fi")
                    assert machine.succeed(f"sha256sum {gateway_dir}/{rotation_parent['id']}-delivery*.json") == old_receipts
                    assert json.loads(machine.succeed(command + "start" + args, timeout=320))["result"]["ready"] == [pg, llm]
                    assert machine.succeed(sql + shlex.quote("SELECT value FROM wave1_retention")).strip() == "42"
    machine.fail(state_command(0, "promoter", "promote --expect genesis"))
    save(private + "/execution.json", {"apiVersion": "aginctus.dev/project-execution-policy/v1alpha1", "grants": [
        {"peerSha256": fingerprint("promoter"), **binding, "environmentId": descriptors[0]["id"],
         "revisionId": revisions[0]["id"], "workloadId": "worker", "operation": action}
         for action in ("reconcile", "stop", "remove")] + [{
         "peerSha256": fingerprint("member"), **binding, "environmentId": descriptors[0]["id"],
         "revisionId": revisions[0]["id"], "workloadId": "worker", "operation": "recover"}]})
    machine.succeed(f"incus file push {private}/execution.json environment-state-service/etc/aginctus/execution.json"
                    " --project ${protectedProject} --uid 0 --gid 0 --mode 0644")
    reconcile = f"reconcile --workload worker --expect {revisions[0]['id']} --host-grant ${hostGrant}"
    machine.fail(state_command(0, "member", reconcile))
    # Missing observer and changed live host policy must both fail before create.
    machine.fail(state_command(0, "promoter", reconcile))
    machine.succeed("systemctl start workload-bridge.socket")
    machine.succeed("incus network set state-mgmt user.aginctus.resource=foreign")
    machine.fail(state_command(0, "promoter", reconcile))
    machine.fail("incus info selected-worker --project ${project}")
    machine.succeed("incus network set state-mgmt user.aginctus.resource=management-network")
    observed = f"plan-native --workload worker --expect {revisions[0]['id']} --host-grant ${hostGrant}"
    plan = json.loads(machine.succeed(state_command(0, "member", observed), timeout=90))
    assert not plan["writerPin"] and plan["revision"] == revisions[0]["id"]
    assert [stage["resourceId"] for stage in plan["result"]["native"]["previews"]] == ["management-network", "worker"]
    assert not plan["result"]["native"]["effects"]
    machine.fail("incus info selected-worker --project ${project}")
    first = json.loads(machine.succeed(state_command(0, "promoter", reconcile), timeout=90))
    first_effects = first["result"]["native"]["effects"]
    assert [effect["effect"]["action"] for effect in first_effects] == ["create", "start"]
    assert all(effect["outcome"] == "applied" for effect in first_effects)
    machine.succeed("incus list selected-worker --project ${project} --format json | jq -e 'length == 1 and .[0].status == \"Running\"'")
    second = json.loads(machine.succeed(state_command(0, "promoter", reconcile), timeout=90))
    assert not second["result"]["native"]["effects"], "repeat reconciliation submitted writes"
    journal = f"${mount}/environments/{descriptors[0]['id']}/native-operations/{first['operationId']}.json"
    machine.succeed(owner + f" cat {journal} | jq -e '.status == \"completed\"'")
    inspect = f"operations --workload worker --revision {revisions[0]['id']}"
    machine.fail(state_command(0, "promoter", inspect))
    inspection_grant = {"peerSha256": fingerprint("member"), **binding,
                        "environmentId": descriptors[0]["id"], "revisionId": revisions[0]["id"],
                        "workloadId": "worker", "operation": "inspect"}
    machine.succeed(f"jq --argjson grant {shlex.quote(compact(inspection_grant))} '.grants += [$grant]'"
                    f" {private}/execution.json >{private}/inspection.json")
    machine.succeed(f"incus file push {private}/inspection.json environment-state-service/etc/aginctus/execution.json"
                    " --project ${protectedProject} --uid 0 --gid 0 --mode 0644")
    listing = json.loads(machine.succeed(state_command(0, "member", inspect)))["operations"]
    assert any(item["id"] == first["operationId"] and not item["unresolved"] for item in listing)
    details = json.loads(machine.succeed(state_command(0, "member", inspect + f" {first['operationId']}")))["operations"]
    assert [effect["action"] for effect in details[0]["effects"]] == ["create", "start"]
    daemon_ids = [effect["daemonOperationId"] for effect in details[0]["effects"]]
    assert len(set(daemon_ids)) == 2 and all(len(identity) == 36 for identity in daemon_ids)
    machine.fail(state_command(0, "member", reconcile))
    incarnation = machine.succeed("incus list selected-worker --project ${project} --format json | jq -er '.[0].created_at'").strip()
    machine.fail(state_command(0, "promoter", reconcile + " --operation stop --instance-created-at 2000-01-01T00:00:00Z"))
    stopped = json.loads(machine.succeed(state_command(0, "promoter", reconcile + f" --operation stop --instance-created-at {incarnation}"), timeout=90))
    assert [effect["effect"]["action"] for effect in stopped["result"]["native"]["effects"]] == ["stop"]
    with subtest("recover an interrupted acknowledged daemon task"):
        coordination = (f"curl -fsS --cacert {private}/state.crt --cert {private}/promoter.crt"
                        f" --key {private}/promoter.key https://${serviceIP}:8444/v1/native-execution"
                        " -H 'Content-Type: application/json'")

        def step(name, operation="reconcile", **fields):
            body = {"apiVersion": "aginctus.dev/project-native-execution/v1alpha1", "step": name,
                    "revision": revisions[0], "workloadId": "worker", "operation": operation, **fields}
            return f"{coordination} --data-binary {shlex.quote(compact(body))}"

        attempt = json.loads(machine.succeed(step("acquire")))["id"]
        recover = f"operations {attempt} --workload worker --revision {revisions[0]['id']} --recover"
        machine.fail(state_command(0, "member", recover))
        machine.fail(state_command(0, "promoter", reconcile))
        machine.succeed(step("begin", id=attempt, action="start", sequence=1))
        daemon = "curl -fsS --unix-socket /var/lib/incus/unix.socket http://localhost"
        update = shlex.quote("/1.0/instances/selected-worker/state?project=${project}")
        submitted = json.loads(machine.succeed(f"{daemon}{update} -X PUT -d '{{\"action\":\"start\"}}'"))
        task = submitted["operation"].split("?")[0]
        assert task.startswith("/1.0/operations/")
        machine.succeed(step("submitted", id=attempt, sequence=1, daemonOperationId=task.rsplit("/", 1)[1]))
        machine.succeed(f"{daemon}{task}/wait?project=${project} | jq -e '.metadata.status == \"Success\"'",
                        step("applied", id=attempt, sequence=1),
                        guest + " systemctl restart aginctus-project-state.service")
        result = json.loads(machine.succeed(state_command(0, "member", recover)))
        assert result["recovered"] and result["operationId"] == attempt
        again = json.loads(machine.succeed(state_command(0, "promoter", reconcile), timeout=90))
        assert not again["result"]["native"]["effects"], "recovery replayed a successful task"
        stop_attempt = json.loads(machine.succeed(step("acquire", operation="stop")))["id"]
        recover_stop = f"operations {stop_attempt} --workload worker --revision {revisions[0]['id']} --recover"
        machine.fail(state_command(0, "member", recover_stop))
        machine.succeed(step("begin", operation="stop", id=stop_attempt, action="stop", sequence=1))
        submitted_stop = json.loads(machine.succeed(f"{daemon}{update} -X PUT -d '{{\"action\":\"stop\",\"force\":true}}'"))
        stop_task = submitted_stop["operation"].split("?")[0]
        assert stop_task.startswith("/1.0/operations/")
        machine.succeed(step("submitted", operation="stop", id=stop_attempt, sequence=1, daemonOperationId=stop_task.rsplit("/", 1)[1]),
                        f"{daemon}{stop_task}/wait?project=${project} | jq -e '.metadata.status == \"Success\"'",
                        step("applied", operation="stop", id=stop_attempt, sequence=1),
                        guest + " systemctl restart aginctus-project-state.service")
        result = json.loads(machine.succeed(state_command(0, "member", recover_stop)))
        assert result["recovered"] and result["operationId"] == stop_attempt
    machine.succeed("incus list selected-worker --project ${project} --format json | jq -e 'length == 1 and .[0].status == \"Stopped\"'")
    removed = json.loads(machine.succeed(state_command(0, "promoter", reconcile + f" --operation remove --instance-created-at {incarnation}"), timeout=90))
    assert [effect["effect"]["action"] for effect in removed["result"]["native"]["effects"]] == ["delete"]
    machine.fail("incus info selected-worker --project ${project}")

    with subtest("installed Herdr planning and authorized identity bootstrap"):
        ops = [{"peerSha256": fingerprint("promoter"), **binding, "environmentId": descriptors[0]["id"],
                "revisionId": revisions[0]["id"], "workloadId": "herdr-client", "operation": op}
               for op in ("herdr-reconcile", "herdr-bootstrap")]
        herdr_policy = private + "/herdr-policy.json"
        target = "environment-state-service/etc/aginctus/execution.json --project ${protectedProject} --uid 0 --gid 0 --mode 0644"
        save(herdr_policy, {"apiVersion": "aginctus.dev/project-execution-policy/v1alpha1", "grants": ops[:1]})
        machine.succeed(f"incus file push {herdr_policy} {target}")
        machine.succeed(f"jq '.workloadId = \"herdr-client\" | .instance = \"fixture-herdr\"' {private}/host.json >{private}/herdr-host.json",
                        f"install -m 0644 {private}/herdr-host.json ${hostGrant}")
        select = f"--herdr --expect {revisions[0]['id']} --host-grant ${hostGrant}"
        preview_herdr = json.loads(machine.succeed(state_command(0, "member", "plan-native " + select + " --bootstrap-herdr-state")))
        assert not preview_herdr["writerPin"] and not preview_herdr["result"]["native"]["effects"]
        machine.fail(state_command(0, "promoter", "reconcile " + select))
        machine.fail(state_command(0, "promoter", "reconcile " + select + " --bootstrap-herdr-state"))
        state_volume = "fixture-herdr-state-system"
        machine.fail(f"incus storage volume show default {state_volume} --project ${project}")
        save(herdr_policy, {"apiVersion": "aginctus.dev/project-execution-policy/v1alpha1", "grants": ops})
        machine.succeed(f"incus file push {herdr_policy} {target}")
        machine.succeed("incus network set state-mgmt user.aginctus.resource=foreign")
        machine.fail(state_command(0, "promoter", "reconcile " + select + " --bootstrap-herdr-state"))
        machine.fail(f"incus storage volume show default {state_volume} --project ${project}")
        machine.succeed("incus network set state-mgmt user.aginctus.resource=management-network")
        boot = json.loads(machine.succeed(state_command(0, "promoter", "reconcile " + select + " --bootstrap-herdr-state")))
        assert [effect["effect"]["action"] for effect in boot["result"]["native"]["effects"]] == ["create", "create", "start"]
        volume_before = machine.succeed(f"incus storage volume show default {state_volume} --project ${project}")
        again = json.loads(machine.succeed(state_command(0, "promoter", "reconcile " + select)))
        assert not again["result"]["native"]["effects"]
        assert machine.succeed(f"incus storage volume show default {state_volume} --project ${project}") == volume_before
        herdr_inspect = f"operations --herdr --revision {revisions[0]['id']}"
        machine.fail(state_command(0, "member", herdr_inspect))
        ordinary = {"peerSha256": fingerprint("member"), **binding, "environmentId": descriptors[0]["id"],
                    "revisionId": revisions[0]["id"], "workloadId": "herdr-client", "operation": "inspect"}
        herdr_grant = {**ordinary, "operation": "herdr-inspect"}
        save(herdr_policy, {"apiVersion": "aginctus.dev/project-execution-policy/v1alpha1", "grants": ops + [ordinary]})
        machine.succeed(f"incus file push {herdr_policy} {target}")
        machine.fail(state_command(0, "member", herdr_inspect))
        save(herdr_policy, {"apiVersion": "aginctus.dev/project-execution-policy/v1alpha1", "grants": ops + [herdr_grant]})
        machine.succeed(f"incus file push {herdr_policy} {target}")
        herdr_list = json.loads(machine.succeed(state_command(0, "member", herdr_inspect)))["operations"]
        assert any(item["id"] == boot["operationId"] for item in herdr_list)
        herdr_detail = json.loads(machine.succeed(state_command(0, "member", herdr_inspect + " " + boot["operationId"])))["operations"]
        assert herdr_detail[0]["id"] == boot["operationId"]
        machine.fail(state_command(0, "member", herdr_inspect + " " + boot["operationId"] + " --recover"))
        machine.fail(state_command(0, "member", f"operations --gateway --revision {revisions[0]['id']}"))
        machine.fail(state_command(0, "member", f"operations --herdr --gateway --revision {revisions[0]['id']}"))

        gw_exec = {"peerSha256": fingerprint("promoter"), **binding, "environmentId": descriptors[1]["id"],
                   "revisionId": revisions[1]["id"], "workloadId": "gateway-credentials", "operation": "gateway-provision"}
        gw_inspect = {**gw_exec, "peerSha256": fingerprint("member"), "operation": "gateway-inspect"}
        save(herdr_policy, {"apiVersion": "aginctus.dev/project-execution-policy/v1alpha1", "grants": [gw_exec]})
        machine.succeed(f"incus file push {herdr_policy} {target}")
        coordination = (f"curl -fsS --cacert {private}/state.crt --cert {private}/promoter.crt"
                        f" --key {private}/promoter.key https://${serviceIP}:8444/v1/native-execution"
                        " -H 'Content-Type: application/json'")
        request = {"apiVersion": "aginctus.dev/project-native-execution/v1alpha1", "step": "acquire",
                   "revision": revisions[1], "workloadId": "gateway-credentials", "operation": "gateway-provision"}
        gw_id = json.loads(machine.succeed(coordination + " --data-binary " + shlex.quote(compact(request))))["id"]
        machine.succeed(coordination + " --data-binary " + shlex.quote(compact({**request, "step": "begin", "id": gw_id, "action": "alias-postgres", "sequence": 1})))
        machine.succeed(coordination + " --data-binary " + shlex.quote(compact({**request, "step": "applied", "id": gw_id, "sequence": 1})))
        machine.succeed(coordination + " --data-binary " + shlex.quote(compact({**request, "step": "finish", "id": gw_id, "sequence": 1, "succeeded": True})))
        gw_select = f"operations --gateway --revision {revisions[1]['id']}"
        machine.fail(state_command(1, "member", gw_select))
        save(herdr_policy, {"apiVersion": "aginctus.dev/project-execution-policy/v1alpha1", "grants": [gw_exec, gw_inspect]})
        machine.succeed(f"incus file push {herdr_policy} {target}")
        gw_list = json.loads(machine.succeed(state_command(1, "member", gw_select)))["operations"]
        assert any(item["id"] == gw_id for item in gw_list), f"gateway operation missing: {gw_list}"
        assert json.loads(machine.succeed(state_command(1, "member", gw_select + " " + gw_id)))["operations"][0]["id"] == gw_id
        machine.fail(state_command(1, "member", gw_select + " " + gw_id + " --recover"))
        # Restore Herdr grants after the separate gateway-inspection checks.
        save(herdr_policy, {"apiVersion": "aginctus.dev/project-execution-policy/v1alpha1", "grants": ops})
        machine.succeed(f"incus file push {herdr_policy} {target}")
        instance_at = machine.succeed("incus list fixture-herdr --project ${project} --format json | jq -er '.[0].created_at'").strip()
        volume_at = machine.succeed(f"incus query '/1.0/storage-pools/default/volumes/custom/{state_volume}?project=${project}' | jq -er '.created_at'").strip()
        machine.succeed("incus exec fixture-herdr --project ${project} -- sh -c 'printf retained-marker >/var/lib/aginctus/state/system/wave2-marker'")
        pins = f" --instance-created-at {shlex.quote(instance_at)} --herdr-state-created-at {shlex.quote(volume_at)}"
        stop = "reconcile " + select + " --operation stop" + pins
        remove = "reconcile " + select + " --operation remove --discard-herdr-root" + pins
        machine.fail(state_command(0, "promoter", stop))
        machine.fail(state_command(0, "promoter", remove))
        stop_grant = {**ops[0], "operation": "herdr-stop"}
        remove_grant = {**ops[0], "operation": "herdr-remove"}
        save(herdr_policy, {"apiVersion": "aginctus.dev/project-execution-policy/v1alpha1", "grants": ops + [remove_grant]})
        machine.succeed(f"incus file push {herdr_policy} {target}")
        machine.fail(state_command(0, "promoter", remove))  # Running root cannot be removed.
        save(herdr_policy, {"apiVersion": "aginctus.dev/project-execution-policy/v1alpha1", "grants": ops + [stop_grant]})
        machine.succeed(f"incus file push {herdr_policy} {target}")
        machine.fail(state_command(0, "promoter", stop.replace(shlex.quote(instance_at), "2000-01-01T00:00:00Z")))
        machine.fail(state_command(0, "promoter", stop.replace(shlex.quote(volume_at), "2000-01-01T00:00:00Z")))
        machine.fail(state_command(0, "promoter", remove))
        with subtest("recover an interrupted acknowledged Herdr stop"):
            recover_grant = {**herdr_grant, "operation": "herdr-recover"}
            save(herdr_policy, {"apiVersion": "aginctus.dev/project-execution-policy/v1alpha1", "grants": ops + [stop_grant, herdr_grant, ordinary]})
            machine.succeed(f"incus file push {herdr_policy} {target}")
            def herdr_step(name, **fields):
                body = {"apiVersion": "aginctus.dev/project-native-execution/v1alpha1", "step": name,
                        "revision": revisions[0], "workloadId": "herdr-client", "operation": "herdr-stop", **fields}
                return coordination + " --data-binary " + shlex.quote(compact(body))
            attempt = json.loads(machine.succeed(herdr_step("acquire")))["id"]
            recover_herdr = herdr_inspect + " " + attempt + " --recover"
            machine.fail(state_command(0, "member", recover_herdr))  # Inspection is not recovery authority.
            save(herdr_policy, {"apiVersion": "aginctus.dev/project-execution-policy/v1alpha1", "grants": ops + [stop_grant, herdr_grant, ordinary, recover_grant]})
            machine.succeed(f"incus file push {herdr_policy} {target}")
            machine.fail(state_command(0, "member", recover_herdr))  # Active writer and missing task.
            machine.succeed(herdr_step("begin", id=attempt, action="stop", sequence=1))
            machine.fail(state_command(0, "member", recover_herdr))  # Unacknowledged effect.
            herdr_update = shlex.quote("/1.0/instances/fixture-herdr/state?project=${project}")
            submitted = json.loads(machine.succeed(f"{daemon}{herdr_update} -X PUT -d '{{\"action\":\"stop\",\"force\":true}}'"))
            task = submitted["operation"].split("?")[0]
            assert task.startswith("/1.0/operations/")
            machine.succeed(herdr_step("submitted", id=attempt, sequence=1, daemonOperationId=task.rsplit("/", 1)[1]),
                            f"{daemon}{task}/wait?project=${project} | jq -e '.metadata.status == \"Success\"'",
                            herdr_step("applied", id=attempt, sequence=1))
            machine.fail(state_command(0, "member", recover_herdr))  # A live session retains writer exclusion.
            machine.succeed(guest + " systemctl restart aginctus-project-state.service")
            result = json.loads(machine.succeed(state_command(0, "member", recover_herdr)))
            assert result["recovered"] and result["operationId"] == attempt
            assert machine.succeed(f"incus query '/1.0/storage-pools/default/volumes/custom/{state_volume}?project=${project}' | jq -er '.created_at'").strip() == volume_at
            restarted = json.loads(machine.succeed(state_command(0, "promoter", "reconcile " + select), timeout=90))
            assert [effect["effect"]["action"] for effect in restarted["result"]["native"]["effects"]] == ["start"]
            assert machine.succeed("incus exec fixture-herdr --project ${project} -- cat /var/lib/aginctus/state/system/wave2-marker").strip() == "retained-marker"
        stopped_herdr = json.loads(machine.succeed(state_command(0, "promoter", stop), timeout=90))
        assert [effect["effect"]["action"] for effect in stopped_herdr["result"]["native"]["effects"]] == ["stop"]
        assert not json.loads(machine.succeed(state_command(0, "promoter", stop)))["result"]["native"]["effects"]
        machine.fail(state_command(0, "promoter", remove))
        save(herdr_policy, {"apiVersion": "aginctus.dev/project-execution-policy/v1alpha1", "grants": ops + [remove_grant]})
        machine.succeed(f"incus file push {herdr_policy} {target}")
        machine.fail(state_command(0, "promoter", remove.replace(" --discard-herdr-root", "")))
        removed_herdr = json.loads(machine.succeed(state_command(0, "promoter", remove), timeout=90))
        assert [effect["effect"]["action"] for effect in removed_herdr["result"]["native"]["effects"]] == ["delete"]
        machine.fail("incus info fixture-herdr --project ${project}")
        assert machine.succeed(f"incus query '/1.0/storage-pools/default/volumes/custom/{state_volume}?project=${project}' | jq -er '.created_at'").strip() == volume_at
        reinstated = json.loads(machine.succeed(state_command(0, "promoter", "reconcile " + select), timeout=90))
        assert [effect["effect"]["action"] for effect in reinstated["result"]["native"]["effects"]] == ["create", "start"]
        assert machine.succeed(f"incus query '/1.0/storage-pools/default/volumes/custom/{state_volume}?project=${project}' | jq -er '.created_at'").strip() == volume_at
        assert machine.succeed("incus exec fixture-herdr --project ${project} -- cat /var/lib/aginctus/state/system/wave2-marker").strip() == "retained-marker"

    def digests():
        paths = ["${mount}/authority.json"]
        for i, r in enumerate(revisions):
            root = f"${mount}/environments/{descriptors[i]['id']}"
            paths.extend([root + "/active.json", root + "/revisions/" + r["id"] + ".json"])
        return machine.succeed(owner + " sha256sum " + " ".join(paths))

    before = digests()
    for i, r in enumerate(revisions):
        assert status(i)["revision"]["id"] == r["id"]

    machine.succeed("incus stop environment-state-service --project ${protectedProject} --force", timeout=180)
    machine.succeed("incus delete environment-state-service --project ${protectedProject}")
    machine.succeed("incus storage volume show default environment-accepted-data --project ${protectedProject}")
    provision()
    assert machine.succeed(owner + " ${cli}/bin/aginctus serve project-state bootstrap").strip() == "reopened"
    start_service()
    for i, r in enumerate(revisions):
        assert status(i)["revision"]["id"] == r["id"]
    assert digests() == before, "retained authority or accepted records changed on recreation"

    with subtest("historical component operation inspection"):
        previous = revisions[0]
        next_candidate = json.loads(machine.succeed(f"cat {operator_dir}/candidate-0.json"))
        next_candidate["herdr"]["allowStateBootstrap"] = False
        save(f"{operator_dir}/candidate-0.json", next_candidate)
        machine.succeed(f"chown stateoperator {operator_dir}/candidate-0.json")
        save(private + "/historical-promotion.json", {"apiVersion": "aginctus.dev/project-promotion-policy/v1alpha1",
             "grants": [{**grants[0], "expectedId": previous["id"], "candidateDigest": hashlib.sha256(compact(next_candidate).encode()).hexdigest()}]})
        machine.succeed(f"incus file push {private}/historical-promotion.json environment-state-service/etc/aginctus/promotion.json --project ${protectedProject} --uid 0 --gid 0 --mode 0644")
        revisions[0] = json.loads(machine.succeed(state_command(0, "promoter", "promote --expect " + previous["id"])))
        assert revisions[0]["id"] != previous["id"]
        historic_grant = {"peerSha256": fingerprint("member"), **binding, "environmentId": descriptors[0]["id"],
                          "revisionId": previous["id"], "workloadId": "herdr-client", "operation": "herdr-inspect"}
        save(herdr_policy, {"apiVersion": "aginctus.dev/project-execution-policy/v1alpha1", "grants": [historic_grant]})
        machine.succeed(f"incus file push {herdr_policy} {target}")
        historic = f"operations --herdr --revision {previous['id']}"
        assert json.loads(machine.succeed(state_command(0, "member", historic + " " + boot["operationId"])))["operations"][0]["id"] == boot["operationId"]
        machine.fail(state_command(0, "member", f"operations --herdr --revision {revisions[0]['id']}"))

    # Probe the listener directly: a denied operator CLI alone could mean
    # that its preliminary Incus connection failed before reaching mTLS.
    url = shlex.quote("https://${serviceIP}:8444/v1/accepted?environment=" + descriptors[0]["id"])
    member_read = (f"curl -sS --max-time 10 --cacert {private}/state.crt"
                   f" --cert {private}/member.crt --key {private}/member.key"
                   f" --output /dev/null --write-out '%{{http_code}}' {url}")
    assert machine.succeed(member_read).strip() == "200"
    with subtest("exact component grant and live execution boundary"):
        policy = private + "/domain-execution.json"
        target = "environment-state-service/etc/aginctus/execution.json --project ${protectedProject} --uid 0 --gid 0 --mode 0644"
        deliver = {"peerSha256": fingerprint("member"), **binding, "environmentId": gateway_env,
                   "revisionId": revisions[1]["id"], "workloadId": "gateway-credentials", "operation": "gateway-deliver"}

        def install_domain_policy(entries):
            save(policy, {"apiVersion": "aginctus.dev/project-execution-policy/v1alpha1", "grants": entries})
            machine.succeed(f"incus file push {policy} {target}")

        def domain_step(step, **overrides):
            body = {"apiVersion": "aginctus.dev/project-native-execution/v1alpha1", "step": step,
                    "revision": revisions[1], "workloadId": "gateway-credentials", "operation": "gateway-deliver", **overrides}
            return (f"curl -fsS --cacert {private}/state.crt --cert {private}/member.crt --key {private}/member.key"
                    f" https://${serviceIP}:8444/v1/native-execution -H 'Content-Type: application/json' --data-binary {shlex.quote(compact(body))}")

        install_domain_policy([deliver])
        machine.fail(domain_step("acquire", revision=revisions[0]))
        machine.fail(domain_step("acquire", operation="reconcile"))
        attempt = json.loads(machine.succeed(domain_step("acquire")))["id"]
        machine.succeed(domain_step("check", id=attempt))
        machine.fail(domain_step("begin", id=attempt, action="start", sequence=1))
        machine.succeed(domain_step("begin", id=attempt, action="deliver", sequence=1))
        machine.fail(domain_step("submitted", id=attempt, sequence=1, daemonOperationId="ffffffff-ffff-4fff-8fff-ffffffffffff"))
        machine.succeed(domain_step("applied", id=attempt, sequence=1))
        machine.succeed(domain_step("finish", id=attempt, sequence=1, succeeded=True))
        if startup:
            # Exercise a partial destination last: an uncertain delivery must
            # retain its journal fence rather than be repaired or overwritten.
            install_domain_policy(successor_policy)
            stop = command + "stop" + args
            remove = command + "remove" + args
            current = [machine.succeed(f"incus list {name} {gateway_scope} --format json | jq -er '.[0].created_at'").strip() for name in (pg, llm)]
            identities = {}
            for role, name in (("postgres", pg), ("litellm", llm)):
                detail = json.loads(machine.succeed(f"incus query '/1.0/instances/{name}?project={gateway_project}'"))
                identities[role] = (detail["config"]["volatile.uuid"], detail["created_at"])
            machine.succeed(stop + " " + " ".join(map(shlex.quote, current)), timeout=150)
            machine.succeed(removal("litellm"), timeout=180)
            machine.succeed(removal("postgres"), timeout=180)
            machine.succeed(command + "provision" + args, timeout=180)
            new = [machine.succeed(f"incus list {name} {gateway_scope} --format json | jq -er '.[0].created_at'").strip() for name in (pg, llm)]
            machine.succeed(f"printf synthetic-partial >{private}/partial-marker",
                            f"incus file push --create-dirs {private}/partial-marker {pg}/run/aginctus/partial-marker {gateway_scope}")
            machine.fail(republish + republish_args(current, new))
            machine.succeed(f"incus file pull {pg}/run/aginctus/partial-marker {private}/partial-readback {gateway_scope}",
                            f"cmp {private}/partial-marker {private}/partial-readback")
        else:
            attempt = json.loads(machine.succeed(domain_step("acquire")))["id"]
            machine.succeed(domain_step("begin", id=attempt, action="deliver", sequence=1))
            install_domain_policy([])
            machine.fail(domain_step("check", id=attempt, sequence=1))
        install_domain_policy([deliver])
        machine.succeed(guest + " systemctl restart aginctus-project-state.service")
        machine.wait_until_succeeds(member_read + " | grep -x 200", timeout=30)
        conflict = domain_step("acquire").replace("curl -fsS", "curl -sS -o /dev/null -w '%{http_code}'", 1)
        assert machine.succeed(conflict).strip() == "409"
    machine.succeed("incus config trust remove " + fingerprint("member"))
    assert machine.succeed(member_read).strip() == "403"
    assert status(0)["revision"]["id"] == revisions[0]["id"], "revocation blocked the independent promoter read"
    machine.succeed("incus list --project default --format json | jq -e 'length == 0'")
    print("INSTALLED PROJECT STATE: mounted bootstrap, exact-grant mTLS promotion, retained reopen and two histories")
  '';
}

// Package catalog owns declarative validation metadata, not execution authority.
package catalog

// Tier classifies the resources and authority required to execute a check.
type Tier string

const (
	Hermetic   Tier = "hermetic"
	Disposable Tier = "disposable_vm"
)

// Surface distinguishes operator-discoverable batch scenarios from experiments.
// Neither value authorizes untrusted agents to invoke VM or host operations.
type Surface string

const (
	Operator Surface = "operator_batch"
	Internal Surface = "internal_feasibility"
)

// Suite is a fixed hermetic check invoked through an existing just recipe.
// Authority is metadata for the caller, never a privilege grant.
type Authority string

const (
	DeveloperCI        Authority = "developer_ci"
	OperatorVM         Authority = "operator_owned_disposable_vm"
	InternalExperiment Authority = "internal_feasibility"
)

type Suite struct {
	ID               string
	Recipe           string
	Tier             Tier
	Authority        Authority
	TimeoutSeconds   int
	EvidenceContract string
}

// Scenario is a pinned NixOS test. Evidence means the existing v1 VM evidence
// reader accepts its identity, not that the scenario has been executed.
type Scenario struct {
	Name                      string
	Target                    string
	ManagedTarget             string
	Description               string
	Tier                      Tier
	Surface                   Surface
	Networked                 bool
	Evidence                  bool
	Disabled                  bool
	Authority                 Authority
	RequiresExplicitSelection bool
	EvidenceContract          string
}

var hermetic = []Suite{
	{ID: "go", Recipe: "go", Tier: Hermetic, Authority: DeveloperCI, TimeoutSeconds: 3600, EvidenceContract: "hermetic_json_v1"},
	{ID: "lint", Recipe: "lint", Tier: Hermetic, Authority: DeveloperCI, TimeoutSeconds: 3600, EvidenceContract: "hermetic_json_v1"},
	{ID: "python", Recipe: "python", Tier: Hermetic, Authority: DeveloperCI, TimeoutSeconds: 3600, EvidenceContract: "hermetic_json_v1"},
	{ID: "shell-tests", Recipe: "shell-tests", Tier: Hermetic, Authority: DeveloperCI, TimeoutSeconds: 3600, EvidenceContract: "hermetic_json_v1"},
	{ID: "shell", Recipe: "shell", Tier: Hermetic, Authority: DeveloperCI, TimeoutSeconds: 3600, EvidenceContract: "hermetic_json_v1"},
	{ID: "markdown", Recipe: "markdown", Tier: Hermetic, Authority: DeveloperCI, TimeoutSeconds: 3600, EvidenceContract: "hermetic_json_v1"},
	{ID: "docs-examples", Recipe: "docs-examples", Tier: Hermetic, Authority: DeveloperCI, TimeoutSeconds: 3600, EvidenceContract: "hermetic_json_v1"},
	{ID: "nix", Recipe: "nix", Tier: Hermetic, Authority: DeveloperCI, TimeoutSeconds: 3600, EvidenceContract: "hermetic_json_v1"},
}

var scenarios = []Scenario{
	{Name: "smoke", Target: "vm-harness-smoke", Description: "Real guest Incus and Herdr image smoke", Tier: Disposable, Surface: Operator, Evidence: true, Authority: OperatorVM, RequiresExplicitSelection: true, EvidenceContract: "disposable_vm_v1"},
	{Name: "storage-network", Target: "vm-harness-storage-network", Description: "Guest-local Btrfs storage and management bridge", Tier: Disposable, Surface: Operator, Evidence: true, Authority: OperatorVM, RequiresExplicitSelection: true, EvidenceContract: "disposable_vm_v1"},
	{Name: "runtime-lifecycle", Target: "vm-harness-runtime-lifecycle", Description: "Real Herdr/OpenCode provisioning and reconciliation", Tier: Disposable, Surface: Operator, Evidence: true, Authority: OperatorVM, RequiresExplicitSelection: true, EvidenceContract: "disposable_vm_v1"},
	{Name: "acceptance-project-image", Target: "vm-harness-acceptance-project-image", Description: "Gate C explicit project policy, owned image import and cross-process lease", Tier: Disposable, Surface: Operator, Evidence: true, Authority: OperatorVM, RequiresExplicitSelection: true, EvidenceContract: "disposable_vm_v1"},
	{Name: "acceptance-nft", Target: "vm-harness-acceptance-nft", Description: "Gate D guest-local native nftables: DNS/DHCP allow, foreign bridge refusal, reconnect/restart", Tier: Disposable, Surface: Operator, Evidence: true, Authority: OperatorVM, RequiresExplicitSelection: true, EvidenceContract: "disposable_vm_v1"},
	{Name: "acceptance-egress-denial", Target: "vm-harness-acceptance-egress-denial", Description: "Gate D firewalld default-deny egress under reload and daemon outage", Tier: Disposable, Surface: Operator, Evidence: true, Authority: OperatorVM, RequiresExplicitSelection: true, EvidenceContract: "disposable_vm_v1"},
	{Name: "acceptance-firewalld", Target: "vm-harness-acceptance-firewalld", Description: "Gate D real firewalld HTTPS grant/revoke, routing, zone and conntrack safety on guest Incus", Tier: Disposable, Surface: Operator, Evidence: true, Authority: OperatorVM, RequiresExplicitSelection: true, EvidenceContract: "disposable_vm_v1"},
	{Name: "acceptance-state-boundary", Target: "vm-harness-acceptance-state-boundary", Description: "Gate E multi-environment local state fixture and unauthenticated public-CLI refusal", Tier: Disposable, Surface: Operator, Evidence: true, Authority: OperatorVM, RequiresExplicitSelection: true, EvidenceContract: "disposable_vm_v1"},
	{Name: "native-instance", Target: "vm-harness-native-instance", ManagedTarget: "testenv-managed-native-instance", Description: "Native scoped create/config/start-stop and dry-run against disposable Incus", Tier: Disposable, Surface: Operator, Evidence: true, Authority: OperatorVM, RequiresExplicitSelection: true, EvidenceContract: "disposable_vm_v1"},
	{Name: "gateway-topology", Target: "vm-harness-gateway-topology", Description: "Real guest-local LiteLLM/Postgres and Herdr/OpenCode topology (OCI pulls required; no inference)", Tier: Disposable, Surface: Operator, Networked: true, Evidence: true, Authority: OperatorVM, RequiresExplicitSelection: true, EvidenceContract: "disposable_vm_v1"},
	// Feasibility-only: runnable through Python, not exported by the Go CLI
	// or accepted by the existing v1 evidence normalizer.
	{Name: "native-oci", Target: "vm-harness-native-oci", Description: "Experimental native OCI feasibility spike", Tier: Disposable, Surface: Internal, Networked: true, Authority: InternalExperiment, RequiresExplicitSelection: true, EvidenceContract: "none"},
	// Installed protected gateway start with pinned OCI images. Networked and
	// synthetic only; it is not exported by the Go CLI and is not accepted by
	// the existing v1 evidence normalizer.
	{Name: "protected-gateway-start", Target: "vmTests.x86_64-linux.protected-gateway-start", Description: "Installed protected gateway provision, publish and authenticated startup with pinned OCI images", Tier: Disposable, Surface: Internal, Networked: true, Authority: InternalExperiment, RequiresExplicitSelection: true, EvidenceContract: "none"},
	{Name: "native-gateway-stopped-pair", Target: "vm-harness-native-gateway-stopped-pair", Description: "Native stopped gateway pair lifecycle fixture", Tier: Disposable, Surface: Operator, Evidence: true, Authority: OperatorVM, RequiresExplicitSelection: true, EvidenceContract: "disposable_vm_v1"},
	{Name: "native-gateway-stop-retention", Target: "vm-harness-native-gateway-stop-retention", Description: "Native gateway stop and retained state fixture", Tier: Disposable, Surface: Operator, Evidence: true, Authority: OperatorVM, RequiresExplicitSelection: true, EvidenceContract: "disposable_vm_v1"},
	{Name: "native-joined-lifecycle", Target: "vm-harness-native-joined-lifecycle", ManagedTarget: "testenv-managed-native-joined-lifecycle", Description: "Joined accepted workload and Herdr lifecycle fixture", Tier: Disposable, Surface: Operator, Evidence: true, Authority: OperatorVM, RequiresExplicitSelection: true, EvidenceContract: "disposable_vm_v1"},
	{Name: "synthetic-gateway", Target: "vm-harness-synthetic-gateway", Description: "Real guest LiteLLM/Postgres with scoped-key synthetic Responses upstream (no agent tool proof)", Tier: Disposable, Surface: Operator, Networked: true, Evidence: true, Authority: OperatorVM, RequiresExplicitSelection: true, EvidenceContract: "disposable_vm_v1"},
	{Name: "synthetic-tool-gateway", Target: "vm-harness-synthetic-tool-gateway", Description: "Four fake-result Responses tool turns through real LiteLLM (no tool execution)", Tier: Disposable, Surface: Operator, Networked: true, Evidence: true, Authority: OperatorVM, RequiresExplicitSelection: true, EvidenceContract: "disposable_vm_v1"},
	{Name: "full-stack", Target: "vm-harness-full-stack", Description: "Compose full-stack VM suspended pending the native orchestration port (#1115)", Tier: Disposable, Surface: Operator, Networked: true, Evidence: true, Disabled: true, Authority: OperatorVM, RequiresExplicitSelection: true, EvidenceContract: "disposable_vm_v1"},
	{Name: "opencode-tool-loopback", Target: "vm-harness-opencode-tool-loopback", Description: "Guest-isolated pinned OpenCode executing scripted read/edit/Go test tools (no Herdr/gateway)", Tier: Disposable, Surface: Operator, Evidence: true, Authority: OperatorVM, RequiresExplicitSelection: true, EvidenceContract: "disposable_vm_v1"},
	{Name: "acceptance-project-authority", Target: "vmTests.x86_64-linux.incus-project-authority", Description: "Gate C restricted TLS project authority, foreign-resource denial and peer trust lookup/revocation", Tier: Disposable, Surface: Operator, Evidence: true, Authority: OperatorVM, RequiresExplicitSelection: true, EvidenceContract: "disposable_vm_v1"},
	{Name: "acceptance-environment-state", Target: "vmTests.x86_64-linux.environment-project-state-incus", Description: "Gate E installed mounted bootstrap, mTLS CAS and retained environment histories", Tier: Disposable, Surface: Operator, Evidence: true, Authority: OperatorVM, RequiresExplicitSelection: true, EvidenceContract: "disposable_vm_v1"},
	{Name: "acceptance-accepted-state", Target: "vmTests.x86_64-linux.accepted-state-incus", Description: "Gate E guest accepted revision persistence, peer isolation and service recreation", Tier: Disposable, Surface: Operator, Evidence: true, Authority: OperatorVM, RequiresExplicitSelection: true, EvidenceContract: "disposable_vm_v1"},
	{Name: "acceptance-home-manager", Target: "vmTests.x86_64-linux.home-manager-operator", Description: "Gate E privileged/unprivileged host-user operator boundary, HM activation and protected state", Tier: Disposable, Surface: Operator, Evidence: true, Authority: OperatorVM, RequiresExplicitSelection: true, EvidenceContract: "disposable_vm_v1"},
	{Name: "ownership-recovery", Target: "vm-harness-ownership-recovery", Description: "Foreign resource denial and guest daemon recovery", Tier: Disposable, Surface: Operator, Evidence: true, Authority: OperatorVM, RequiresExplicitSelection: true, EvidenceContract: "disposable_vm_v1"},
}

// HermeticSuites returns a defensive copy in the stable report order.
func HermeticSuites() []Suite {
	return append([]Suite(nil), hermetic...)
}

// VMScenarios returns all pinned scenarios, including internal experiments.
// For CLI discovery, filter PublicVMScenarios to enabled scenarios.
func VMScenarios() []Scenario {
	return append([]Scenario(nil), scenarios...)
}

func PublicVMScenarios() []Scenario {
	var result []Scenario
	for _, scenario := range scenarios {
		if scenario.Surface == Operator {
			result = append(result, scenario)
		}
	}
	return result
}

package errcode

import (
	"errors"
	"fmt"
	"strings"
	"testing"
)

func TestStatus(t *testing.T) {
	tests := []struct {
		code Code
		want int
	}{
		{InvalidJSON, 400},
		{InvalidInput, 422},
		{TooLarge, 413},
		{UnsupportedMediaType, 415},
		{MethodNotAllowed, 405},
		{AuthRequired, 401},
		{InvalidCredentials, 401},
		{RateLimited, 429},
		{EnrollmentExpired, 410},
		{NoLinkedUser, 403},
		{MethodOff, 403},
		{CSRF, 403},
		{Forbidden, 403},
		{NotFound, 404},
		{ActionUnknown, 404},
		{ModuleUnavailable, 409},
		{PlanNotFound, 404},
		{PlanExpired, 410},
		{PlanStateChanged, 409},
		{PlanPrincipalMismatch, 403},
		{PlanConfirmationNeeded, 422},
		{PlanGuardFailed, 409},
		{ChangeNotFound, 404},
		{ChangeNotPending, 409},
		{ChangeAmbiguous, 409},
		{LockHeld, 423},
		{Internal, 500},
		{Unavailable, 503},
		{ChangeRevertFailed, 500},
		{HostOffline, 503},
		{HostNoAnswer, 504},
		{HostVersionUnsupported, 409},
		{AgentNotEnrolled, 409},
		{EnrollTokenInvalid, 403},
		{EnrollRateLimited, 429},
		{UpdateInProgress, 409},
		{UpdateUnconfirmedChanges, 409},
		{UpdateDowngradeRefused, 409},
		{UpdateNotFound, 404},
		{UpdateIndexUnavailable, 409},
		{UpdateNothingToRollBack, 409},
		{RolloutInProgress, 409},
		{UpdateSignatureInvalid, 500},
		{UpdatePrevMismatch, 500},
		{UpdateInterrupted, 500},
		{ChildFailed, 500},
		{NeedsRepair, 409},
		{Recovering, 409},
		{UndoConflict, 409},
		{DatabasesEngineRefused, 409},
		{ChangeBusy, 409},
		{DeadlineExceeded, 504},
		{Uninstalling, 409},
		{StreamLimit, 429},
		{Code("no.such_code"), 500},
	}
	for _, tt := range tests {
		if got := tt.code.Status(); got != tt.want {
			t.Errorf("%s.Status() = %d, want %d", tt.code, got, tt.want)
		}
	}
}

// The values are shared contracts: agents, the CLI and the web UI match on
// them.
func TestFleetCodeValues(t *testing.T) {
	for code, want := range map[Code]string{
		Unavailable:              "unavailable",
		HostOffline:              "host.offline",
		HostNoAnswer:             "host.no_answer",
		HostVersionUnsupported:   "host.version_unsupported",
		AgentNotEnrolled:         "agent.not_enrolled",
		EnrollTokenInvalid:       "enroll.token_invalid",
		EnrollRateLimited:        "enroll.rate_limited",
		UpdateInProgress:         "update.in_progress",
		UpdateUnconfirmedChanges: "update.unconfirmed_changes",
		UpdateDowngradeRefused:   "update.downgrade_refused",
		UpdateNotFound:           "update.not_found",
		UpdateIndexUnavailable:   "update.index_unavailable",
		UpdateNothingToRollBack:  "update.nothing_to_roll_back",
		RolloutInProgress:        "rollout.in_progress",
		UpdateSignatureInvalid:   "update.signature_invalid",
		UpdatePrevMismatch:       "update.prev_mismatch",
		UpdateInterrupted:        "update.interrupted",
	} {
		if string(code) != want || !Known(code) {
			t.Errorf("code %q: want value %q registered", code, want)
		}
	}
}

// The lifecycle codes are shared contracts too; the titles are the ones
// problem details and change errors show.
func TestLifecycleCodes(t *testing.T) {
	tests := []struct {
		code         Code
		value, title string
	}{
		{ChildFailed, "core.child_failed", "A composite step failed"},
		{NeedsRepair, "core.needs_repair", "Change needs repair"},
		{Recovering, "core.recovering", "Recovery in progress"},
		{UndoConflict, "core.undo_conflict", "Undo window closed"},
		{ChangeBusy, "core.change_busy", "Change busy"},
		{DeadlineExceeded, "core.deadline_exceeded", "Action deadline exceeded"},
		{Uninstalling, "core.uninstalling", "Host is being uninstalled"},
		{StreamLimit, "core.stream_limit", "Too many streams"},
	}
	for _, tt := range tests {
		if string(tt.code) != tt.value || !Known(tt.code) || tt.code.Title() != tt.title {
			t.Errorf("code %q: known %v, title %q; want value %q registered with title %q",
				tt.code, Known(tt.code), tt.code.Title(), tt.value, tt.title)
		}
	}
}

func TestEveryCodeHasATitle(t *testing.T) {
	for code, i := range registry {
		if i.title == "" {
			t.Errorf("%s has no title", code)
		}
	}
	if Code("no.such_code").Title() != "Internal error" {
		t.Errorf("unknown code title = %q", Code("no.such_code").Title())
	}
}

func TestFrom(t *testing.T) {
	coded := New(PlanExpired, "plan 01J expired")
	if got := From(fmt.Errorf("apply: %w", coded)); got != coded {
		t.Errorf("From(wrapped) = %v, want the original *Error", got)
	}
	cause := errors.New("disk full")
	got := From(cause)
	if got.Code != Internal || !errors.Is(got, cause) || got.Detail != "" {
		t.Errorf("From(plain) = %+v, want Internal wrapping the cause with no detail", got)
	}
}

// The module and core codes of the v1 completion spec (section 11) are
// shared contracts: modules, the CLI and the web UI match on their values,
// and problem details show their titles.
func TestSection11Codes(t *testing.T) {
	tests := []struct {
		code   Code
		value  string
		status int
		title  string
	}{
		{FirewallManualRequired, "firewall.manual_required", 409, "Manual action required"},
		{FirewallUnsupportedIntegration, "firewall.unsupported_integration", 409, "Docker integration unsupported"},
		{FirewallUnsupportedConfiguration, "firewall.unsupported_configuration", 409, "Firewall configuration unsupported"},
		{FirewallPredictionMismatch, "firewall.prediction_mismatch", 500, "Firewall state differs from the prediction"},
		{FirewallDockerUserInUse, "firewall.docker_user_in_use", 409, "DOCKER-USER holds foreign rules"},
		{DockerEngineUnavailable, "docker.engine_unavailable", 503, "Docker Engine unavailable"},
		{DockerInUse, "docker.in_use", 409, "In use"},
		{ServicesProtected, "services.protected", 409, "Protected unit"},
		{ConsoleLimit, "console.limit", 429, "Console limit reached"},
		{FilesConflict, "files.conflict", 409, "Changed on the host"},
		{FilesNotText, "files.not_text", 422, "Not a text file"},
		{DockerOwned, "docker.owned", 409, "Owned by a Darkpanel module"},
		{DockerComposeUnavailable, "docker.compose_unavailable", 409, "Compose unavailable or project refused"},
		{DockerRegistryRefused, "docker.registry_refused", 422, "Refused by the registry"},
		{DockerRegistryUnreachable, "docker.registry_unreachable", 409, "Registry not reachable"},
		{DockerRegistryInvalid, "docker.registry_invalid", 422, "Not a container registry"},
		{DockerFailed, "docker.failed", 409, "Refused by Docker"},
		{DockerContainerLog, "docker.container_log", 409, "Only an admin of the host reads it"},
		{DockerNotPossible, "docker.not_possible", 409, "Not possible for Docker"},
		{DockerPullFailed, "docker.pull_failed", 409, "Image not pulled"},
		{TailscaleUnavailable, "tailscale.unavailable", 503, "Tailscale unavailable"},
		{TailscaleRepoConflict, "tailscale.repo_conflict", 409, "Conflicting Tailscale repository"},
		{TailscalePackagePresent, "tailscale.package_present", 409, "Tailscale already installed"},
		{TailscalePackageHeld, "tailscale.package_held", 409, "Tailscale package held"},
		{TailscalePinFailed, "tailscale.pin_failed", 500, "Tailscale pin failed"},
		{TailnetPolicyConflict, "tailnet.policy_conflict", 409, "Policy changed since the plan"},
		{TailnetPolicyInvalid, "tailnet.policy_invalid", 422, "Policy invalid"},
		{CloudNotConnected, "cloud.not_connected", 409, "Account not connected"},
		{CloudAuthFailed, "cloud.auth_failed", 502, "Provider rejected the credentials"},
		{CloudPermissionMissing, "cloud.permission_missing", 502, "Provider permission missing"},
		{CloudRateLimited, "cloud.rate_limited", 503, "Provider rate limit"},
		{CloudUnavailable, "cloud.unavailable", 503, "Provider unavailable"},
		{CloudUncertainOutcome, "cloud.uncertain_outcome", 504, "Provider outcome uncertain"},
		{CloudConflict, "cloud.conflict", 409, "Provider state changed"},
		{CloudCleanupPending, "cloud.cleanup_pending", 409, "Cleanup pending on the account"},
		{NPMUnhealthy, "npm.unhealthy", 503, "Nginx Proxy Manager unhealthy"},
		{NPMNotPublic, "npm.not_public", 409, "Host not publicly reachable"},
		{NPMSetupFailed, "npm.setup_failed", 500, "Nginx Proxy Manager setup failed"},
		{NPMReserved, "npm.reserved", 409, "Reserved by an exposure"},
		{NPMUnsupportedTarget, "npm.unsupported_target", 422, "Unsupported proxy target"},
		{CloudflareReserved, "cloudflare.reserved", 409, "Reserved by an exposure"},
		{CloudflareUnsupportedTarget, "cloudflare.unsupported_target", 422, "Unsupported tunnel target"},
		{CloudflareConnectorMissing, "cloudflare.connector_missing", 409, "No connector for the tunnel on this host"},
		{CloudflareRecordLocked, "cloudflare.record_locked", 409, "Record cannot be changed here"},
		{CloudflareRecordQuota, "cloudflare.record_quota", 409, "Record quota used up"},
		{DERPRegionTaken, "derp.region_taken", 409, "DERP region id taken"},
		{DERPPortInUse, "derp.port_in_use", 409, "Port in use"},
		{UserLastAdmin, "user.last_admin", 409, "Last active admin"},
		{GroupInUse, "group.in_use", 409, "Host group in use"},
		{DERPVerifyFailed, "derp.verify_failed", 500, "DERP verification failed"},
		{DERPNotReady, "derp.not_ready", 409, "DERP server not ready"},
		{DERPNoFallback, "derp.no_fallback", 409, "No other reachable DERP region"},
		{PanelTOTPIncomplete, "panel.totp_incomplete", 409, "TOTP not enrolled for every user"},
		{PanelAlreadyExposed, "panel.already_exposed", 409, "Panel already exposed"},
		{PanelWrongHost, "panel.wrong_host", 422, "Not the controller's host"},
		{PanelNotExposed, "panel.not_exposed", 404, "Panel not exposed"},
		{Quarantined, "core.quarantined", 409, "Controller in restore quarantine"},
		{BaselineNotRunning, "baseline.not_running", 409, "Security checks are not running"},
		{BaselineFindingChanged, "baseline.finding_changed", 409, "The finding has changed"},
		{MonitorsLimit, "monitors.limit", 409, "Monitor limit reached"},
		{MonitorsNotRunning, "monitors.not_running", 409, "Checks are not running"},
		{MonitorsUndoRefused, "monitors.undo_refused", 409, "Undo refused"},
		{WireGuardUnsupported, "wireguard.unsupported", 409, "WireGuard not supported"},
		{WireGuardRangeInUse, "wireguard.range_in_use", 409, "Address range in use"},
		{WireGuardPortInUse, "wireguard.port_in_use", 409, "Port in use"},
		{WireGuardNameInUse, "wireguard.name_in_use", 409, "Name in use"},
		{WireGuardAgentPath, "wireguard.agent_path", 409, "The controller is reached through this network"},
		{WireGuardAgentsUnknown, "wireguard.agents_unknown", 503, "Connected agents not known"},
		{WireGuardNotReady, "wireguard.not_ready", 409, "Host not set up yet"},
		{WireGuardLimitReached, "wireguard.limit_reached", 409, "Limit reached"},
		{HeadscaleNotDeployed, "headscale.not_deployed", 409, "No Headscale server"},
		{HeadscaleAlreadyDeployed, "headscale.already_deployed", 409, "Headscale already deployed"},
		{HeadscaleDataExists, "headscale.data_exists", 409, "Headscale data exists"},
		{HeadscaleDataMissing, "headscale.data_missing", 409, "Headscale data is gone"},
		{HeadscaleNotReady, "headscale.not_ready", 409, "Headscale does not answer"},
		{HeadscaleRelaysUnreachable, "headscale.relays_unreachable", 409, "Relay list out of reach"},
		{HeadscaleNameProxied, "headscale.name_proxied", 409, "Name goes through Cloudflare"},
		{HeadscaleNameTaken, "headscale.name_taken", 409, "Name in use"},
		{HeadscaleInUse, "headscale.in_use", 409, "Still in use"},
		{HeadscaleCodeUnknown, "headscale.code_unknown", 409, "Code not known"},
		{HeadscalePolicyChanged, "headscale.policy_changed", 409, "Policy changed"},
		{HeadscalePolicyInvalid, "headscale.policy_invalid", 422, "Policy invalid"},
		{HeadscaleRefused, "headscale.refused", 422, "Headscale refused the change"},
		{TailscaleOtherNetwork, "tailscale.other_network", 409, "In another network"},
		{TailscaleControlUnreachable, "tailscale.control_unreachable", 409, "Control server out of reach"},
		{TailscaleLoginFailed, "tailscale.login_failed", 409, "Sign-in failed"},
		{TailscaleClientTooOld, "tailscale.client_too_old", 409, "Tailscale too old"},
		{NPMCertificateFailed, "npm.certificate_failed", 409, "Certificate not issued"},
		{BackupsSuperuserNeeded, "backups.superuser_needed", 422, "Superuser rights needed"},
		{BackupsLoadRefused, "backups.load_refused", 409, "Dump cannot be loaded"},
	}
	for _, tt := range tests {
		if string(tt.code) != tt.value || !Known(tt.code) || tt.code.Status() != tt.status || tt.code.Title() != tt.title {
			t.Errorf("code %q: known %v, status %d, title %q; want value %q registered with status %d and title %q",
				tt.code, Known(tt.code), tt.code.Status(), tt.code.Title(), tt.value, tt.status, tt.title)
		}
	}
}

func TestAdminDetail(t *testing.T) {
	foreign := map[Code]bool{
		DatabasesEngineRefused: true, BackupsSuperuserNeeded: true,
		DockerFailed: true, DockerContainerLog: true,
		ServicesRefused: true, TuningSwapFailed: true, Fail2banRefused: true, SshdRefused: true,
		SystemAptFailed: true, SystemAptBusy: true, SystemDpkgInterrupted: true, SystemDiskFull: true,
		SystemRepoSignature: true, SystemBrokenPackages: true, SystemLogindRefused: true,
	}
	for code := range registry {
		if got, want := code.AdminDetail(), foreign[code] || strings.HasPrefix(string(code), "headscale."); got != want {
			t.Errorf("%s.AdminDetail() = %t, want %t", code, got, want)
		}
	}
}

func TestForEveryone(t *testing.T) {
	const words = `ERROR:  value "hunter2" is refused`
	engine := string(DatabasesEngineRefused)
	for _, tc := range []struct {
		message string
		codes   []string
		want    string
	}{
		{words, []string{engine}, DatabasesEngineRefused.Title()},
		{words, []string{string(NeedsRepair), engine}, DatabasesEngineRefused.Title()},
		{words, []string{string(Unavailable), ""}, words},
		{"step a (b on host c): child d is failed: " + engine + ": " + words, []string{string(ChildFailed)},
			"step a (b on host c): child d is failed: " + DatabasesEngineRefused.Title()},
		{"port 80 is in use", []string{"a.code.of.tomorrow"}, "port 80 is in use"},
	} {
		if got := ForEveryone(tc.message, tc.codes...); got != tc.want {
			t.Errorf("ForEveryone(%q, %q) = %q, want %q", tc.message, tc.codes, got, tc.want)
		}
	}
	err := fmt.Errorf("a step: %w", Received(DatabasesEngineRefused, words, nil))
	if got, want := err.Error(), "a step: databases.engine_refused: "+DatabasesEngineRefused.Title(); got != want {
		t.Errorf("the log says %q, want %q", got, want)
	}
	if got := New(DatabasesEngineRefused, words).Error(); !strings.Contains(got, words) {
		t.Errorf("the host's own log says %q, want why", got)
	}
	if got := From(err); got.Detail != words || got.ForEveryone() != DatabasesEngineRefused.Title() {
		t.Errorf("the error lost its detail, or shows it to everyone: %+v", got)
	}
}

func TestAnswered(t *testing.T) {
	for code := range registry {
		none := code == Internal || code == Unavailable || code == HostOffline || code == DeadlineExceeded
		if got := code.Answered(); got == none {
			t.Errorf("%s.Answered() = %t, want %t", code, got, !none)
		}
	}
}

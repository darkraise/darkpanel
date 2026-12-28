// Package errcode is the registry of stable error codes (shared contracts in
// docs/adr/README.md) and the HTTP status each one maps to.
package errcode

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
)

// Code is a stable, machine-readable error code such as "plan.expired".
type Code string

// Codes returned as RFC 9457 problem details before a change exists.
const (
	InvalidJSON            Code = "request.invalid_json"
	InvalidInput           Code = "request.invalid_input"
	TooLarge               Code = "request.too_large"
	UnsupportedMediaType   Code = "request.unsupported_media_type"
	MethodNotAllowed       Code = "method_not_allowed"
	AuthRequired           Code = "auth.required"
	InvalidCredentials     Code = "auth.invalid_credentials" //nolint:gosec // G101: an error code, not a credential
	RateLimited            Code = "auth.rate_limited"
	EnrollmentExpired      Code = "auth.enrollment_expired"
	NoLinkedUser           Code = "auth.no_linked_user"
	MethodOff              Code = "auth.method_off"
	CSRF                   Code = "auth.csrf"
	Forbidden              Code = "auth.forbidden"
	NotFound               Code = "not_found"
	ActionUnknown          Code = "action.unknown"
	ModuleUnavailable      Code = "module.unavailable"
	PlanNotFound           Code = "plan.not_found"
	PlanExpired            Code = "plan.expired"
	PlanStateChanged       Code = "plan.state_changed"
	PlanPrincipalMismatch  Code = "plan.principal_mismatch"
	PlanConfirmationNeeded Code = "plan.confirmation_required"
	PlanGuardFailed        Code = "plan.guard_failed"
	ChangeNotFound         Code = "change.not_found"
	ChangeNotPending       Code = "change.not_pending"
	ChangeAmbiguous        Code = "change.ambiguous"
	LockHeld               Code = "lock.held"
	Internal               Code = "internal"
	Unavailable            Code = "unavailable"
	// NeedsRepair is also the error stored on a change that enters
	// needs_repair, with the code that led there as its cause.
	NeedsRepair  Code = "core.needs_repair"
	Recovering   Code = "core.recovering"
	UndoConflict Code = "core.undo_conflict"
	ChangeBusy   Code = "core.change_busy"
	Uninstalling Code = "core.uninstalling"
	StreamLimit  Code = "core.stream_limit"
	// Step-up (M11 spec section 1.1): an action or endpoint that needs a fresh
	// TOTP code, a caller that cannot give one, and a code of a step already used.
	StepUpRequired    Code = "auth.step_up_required"
	StepUpUnavailable Code = "auth.step_up_unavailable"
	StepUpWait        Code = "auth.step_up_wait" //nolint:gosec // G101: an error code, not a credential
)

// Action-level codes: they appear in a change's error or in the audit log,
// never as an HTTP status of their own.
const (
	ChangeRevertFailed Code = "change.revert_failed"
	ExecOutputTooLarge Code = "exec.output_too_large"
	ExecEnvRefused     Code = "exec.env_refused"
	FilesMarkersBad    Code = "files.markers_invalid"
	JournalOverflow    Code = "journal.overflow"
	JournalPutBack     Code = "journal.put_back"
	ChildFailed        Code = "core.child_failed"
	DeadlineExceeded   Code = "core.deadline_exceeded"
)

// Problem codes of the fleet, enrollment, update and rollout.
const (
	HostOffline              Code = "host.offline"
	HostNoAnswer             Code = "host.no_answer"
	HostVersionUnsupported   Code = "host.version_unsupported"
	AgentNotEnrolled         Code = "agent.not_enrolled"
	EnrollTokenInvalid       Code = "enroll.token_invalid" //nolint:gosec // G101: an error code, not a credential
	EnrollRateLimited        Code = "enroll.rate_limited"
	UpdateInProgress         Code = "update.in_progress"
	UpdateUnconfirmedChanges Code = "update.unconfirmed_changes"
	UpdateDowngradeRefused   Code = "update.downgrade_refused"
	UpdateNotFound           Code = "update.not_found"
	UpdateIndexUnavailable   Code = "update.index_unavailable"
	UpdateNothingToRollBack  Code = "update.nothing_to_roll_back"
	RolloutInProgress        Code = "rollout.in_progress"
)

// Action-level codes of an update: they appear in an update record's error.
const (
	UpdateSignatureInvalid Code = "update.signature_invalid"
	UpdatePrevMismatch     Code = "update.prev_mismatch"
	UpdateInterrupted      Code = "update.interrupted"
)

// Problem codes of the v1 modules and of restore quarantine (spec section
// 11): they answer a request before a change exists.
const (
	FirewallManualRequired           Code = "firewall.manual_required"
	FirewallUnsupportedIntegration   Code = "firewall.unsupported_integration"
	FirewallUnsupportedConfiguration Code = "firewall.unsupported_configuration"
	FirewallDockerUserInUse          Code = "firewall.docker_user_in_use"
	DockerEngineUnavailable          Code = "docker.engine_unavailable"
	DockerInUse                      Code = "docker.in_use"
	ServicesProtected                Code = "services.protected"
	// ServicesRefused carries systemd's own words, see AdminDetail. The other
	// codes of the module carry Darkpanel's: ServicesNotPossible is for a
	// refusal whose reason is known.
	ServicesRefused             Code = "services.refused"
	ServicesNotPossible         Code = "services.not_possible"
	ServicesUnitFailed          Code = "services.unit_failed"
	ServicesStillRunning        Code = "services.still_running"
	ConsoleLimit                Code = "console.limit"
	FilesConflict               Code = "files.conflict"
	FilesNotText                Code = "files.not_text"
	DockerOwned                 Code = "docker.owned"
	DockerComposeUnavailable    Code = "docker.compose_unavailable"
	TailscaleUnavailable        Code = "tailscale.unavailable"
	TailscaleRepoConflict       Code = "tailscale.repo_conflict"
	TailscalePackagePresent     Code = "tailscale.package_present"
	TailscalePackageHeld        Code = "tailscale.package_held"
	TailnetPolicyConflict       Code = "tailnet.policy_conflict"
	TailnetPolicyInvalid        Code = "tailnet.policy_invalid"
	CloudNotConnected           Code = "cloud.not_connected"
	CloudAuthFailed             Code = "cloud.auth_failed"
	CloudPermissionMissing      Code = "cloud.permission_missing"
	CloudRateLimited            Code = "cloud.rate_limited"
	CloudUnavailable            Code = "cloud.unavailable"
	CloudConflict               Code = "cloud.conflict"
	CloudCleanupPending         Code = "cloud.cleanup_pending"
	NPMUnhealthy                Code = "npm.unhealthy"
	NPMNotPublic                Code = "npm.not_public"
	NPMReserved                 Code = "npm.reserved"
	NPMForwardUnanswered        Code = "npm.forward_unanswered"
	NPMForwardUnresolved        Code = "npm.forward_unresolved"
	NPMUnsupportedTarget        Code = "npm.unsupported_target"
	CloudflareReserved          Code = "cloudflare.reserved"
	CloudflareUnsupportedTarget Code = "cloudflare.unsupported_target"
	CloudflareConnectorMissing  Code = "cloudflare.connector_missing"
	CloudflareRecordLocked      Code = "cloudflare.record_locked"
	CloudflareRecordQuota       Code = "cloudflare.record_quota"
	DERPRegionTaken             Code = "derp.region_taken"
	DERPPortInUse               Code = "derp.port_in_use"
	DERPNotReady                Code = "derp.not_ready"
	DERPNoFallback              Code = "derp.no_fallback"
	PanelTOTPIncomplete         Code = "panel.totp_incomplete"
	PanelAlreadyExposed         Code = "panel.already_exposed"
	PanelWrongHost              Code = "panel.wrong_host"
	PanelNotExposed             Code = "panel.not_exposed"
	Quarantined                 Code = "core.quarantined"
	UserLastAdmin               Code = "user.last_admin"
	GroupInUse                  Code = "group.in_use"
)

// Action-level codes of the v1 modules: they appear in a change's error,
// and use their status only when an API call returns them synchronously.
const (
	FirewallPredictionMismatch Code = "firewall.prediction_mismatch"
	TailscalePinFailed         Code = "tailscale.pin_failed"
	CloudUncertainOutcome      Code = "cloud.uncertain_outcome"
	NPMSetupFailed             Code = "npm.setup_failed"
	DERPVerifyFailed           Code = "derp.verify_failed"
)

// Action-level codes of the system module (package management, reboot and
// Docker Engine).
const (
	SystemAptBusy               Code = "system.apt_busy"
	SystemRepoSignature         Code = "system.repo_signature"
	SystemDiskFull              Code = "system.disk_full"
	SystemBrokenPackages        Code = "system.broken_packages"
	SystemDpkgInterrupted       Code = "system.dpkg_interrupted"
	SystemPlanStale             Code = "system.plan_stale"
	SystemSimUnparsed           Code = "system.sim_unparsed"
	SystemNameInvalid           Code = "system.name_invalid"
	SystemProtectedPackage      Code = "system.protected_package"
	SystemRemovalRefused        Code = "system.removal_refused"
	SystemUnattendedAbsent      Code = "system.unattended_absent"
	SystemSettingOverridden     Code = "system.setting_overridden"
	SystemChangePending         Code = "system.change_pending"
	SystemDockerPresent         Code = "system.docker_present"
	SystemDockerRepoConflict    Code = "system.docker_repo_conflict"
	SystemDockerKeyring         Code = "system.docker_keyring"
	SystemDockerLabelled        Code = "system.docker_labelled"
	SystemFirewallPending       Code = "system.firewall_pending"
	SystemFirewallIntegrationOn Code = "system.firewall_integration_on"
	SystemFirewallFlagMismatch  Code = "system.firewall_flag_mismatch"
	SystemPurgeRefused          Code = "system.purge_refused"
	SystemLogindRefused         Code = "system.logind_refused"
	SystemAptFailed             Code = "system.apt_failed"
)

// Action-level codes of the pinned tool downloads (restic).
const (
	ToolsChecksumMismatch Code = "tools.checksum_mismatch"
	ToolsDownloadFailed   Code = "tools.download_failed"
)

// Action-level codes of the backups module.
const (
	BackupsSSHMissing       Code = "backups.ssh_missing"
	BackupsRepoExists       Code = "backups.repo_exists"
	BackupsRepoInUse        Code = "backups.repo_in_use"
	BackupsWrongPassword    Code = "backups.wrong_password"
	BackupsRunning          Code = "backups.running"
	BackupsBusy             Code = "backups.busy"
	BackupsNoSpace          Code = "backups.no_space"
	BackupsDestinationInUse Code = "backups.destination_in_use"
	BackupsSourceRefused    Code = "backups.source_refused"
	BackupsWithheld         Code = "backups.withheld"
	BackupsInterrupted      Code = "backups.interrupted"
	BackupsKitRefused       Code = "backups.kit_refused"
	// BackupsResticFailed carries restic's own words, without any secret and
	// without what tells where the repository is.
	BackupsResticFailed Code = "backups.restic_failed"
	// BackupsSuperuserNeeded refuses a dump that the users who own what it
	// holds cannot load, or tells what PostgreSQL refused them of it.
	BackupsSuperuserNeeded Code = "backups.superuser_needed"
	BackupsLoadRefused     Code = "backups.load_refused"
)

// Action-level codes of the databases module.
const (
	DatabasesVolumeExists    Code = "databases.volume_exists"
	DatabasesUserOwnsObjects Code = "databases.user_owns_objects"
	DatabasesUserHasRights   Code = "databases.user_has_rights"
	DatabasesSystemDatabase  Code = "databases.system_database"
	DatabasesNameUnsupported Code = "databases.name_unsupported"
	// DatabasesNotReady refuses a change of an instance that is not running, or
	// does not let anybody in yet or any more.
	DatabasesNotReady Code = "databases.not_ready"
	// DatabasesEngineRefused carries the engine's own words, see AdminDetail.
	DatabasesEngineRefused Code = "databases.engine_refused"
)

// Action-level codes of the stacks module.
const (
	StacksNameTaken      Code = "stacks.name_taken"
	StacksURLRefused     Code = "stacks.url_refused"
	StacksUndoRefused    Code = "stacks.undo_refused"
	StacksEnvUnencodable Code = "stacks.env_unencodable"
	StacksSSHMissing     Code = "stacks.ssh_missing"
	StacksRestricted     Code = "stacks.restricted"
)

// Codes of the monitors module.
const (
	MonitorsLimit       Code = "monitors.limit"
	MonitorsNotRunning  Code = "monitors.not_running"
	MonitorsUndoRefused Code = "monitors.undo_refused"
)

// Problem codes of the baseline module, the security check of hosts.
const (
	BaselineNotRunning     Code = "baseline.not_running"
	BaselineFindingChanged Code = "baseline.finding_changed"
)

// Codes of the wireguard module. An agent's text says "this host"; the
// controller's names the host.
const (
	WireGuardUnsupported Code = "wireguard.unsupported"
	WireGuardRangeInUse  Code = "wireguard.range_in_use"
	WireGuardPortInUse   Code = "wireguard.port_in_use"
	WireGuardNameInUse   Code = "wireguard.name_in_use"
	// WireGuardAgentPath refuses a change that would end the way by which an
	// agent reaches the controller.
	WireGuardAgentPath Code = "wireguard.agent_path"
	// WireGuardAgentsUnknown is for a moment in which nobody can say whether a
	// change does that.
	WireGuardAgentsUnknown Code = "wireguard.agents_unknown"
	WireGuardNotReady      Code = "wireguard.not_ready"
	WireGuardLimitReached  Code = "wireguard.limit_reached"
)

// Codes of the headscale module. What they say is for admins only, see
// AdminDetail: the module shows nothing to anybody else.
const (
	HeadscaleNotDeployed       Code = "headscale.not_deployed"
	HeadscaleAlreadyDeployed   Code = "headscale.already_deployed"
	HeadscaleDataExists        Code = "headscale.data_exists"
	HeadscaleDataMissing       Code = "headscale.data_missing"
	HeadscaleNotReady          Code = "headscale.not_ready"
	HeadscaleRelaysUnreachable Code = "headscale.relays_unreachable"
	HeadscaleNameProxied       Code = "headscale.name_proxied"
	HeadscaleNameTaken         Code = "headscale.name_taken"
	HeadscaleInUse             Code = "headscale.in_use"
	HeadscaleCodeUnknown       Code = "headscale.code_unknown"
	HeadscalePolicyChanged     Code = "headscale.policy_changed"
	HeadscalePolicyInvalid     Code = "headscale.policy_invalid"
	HeadscaleRefused           Code = "headscale.refused"
)

// Codes of a sign-in at a control server that somebody named.
const (
	TailscaleOtherNetwork       Code = "tailscale.other_network"
	TailscaleControlUnreachable Code = "tailscale.control_unreachable"
	TailscaleLoginFailed        Code = "tailscale.login_failed"
	TailscaleClientTooOld       Code = "tailscale.client_too_old"
)

// TuningSwapFailed carries what the host's program said when it could not
// make the swap file or turn it on or off.
const TuningSwapFailed Code = "tuning.swap_failed"

// Fail2banRefused carries what fail2ban's own program said when it refused a
// setting, a ban or an unban, or did not answer.
const Fail2banRefused Code = "fail2ban.refused"

// Fail2banNoAnswer ends a read that fail2ban's own program did not answer. The
// detail has none of its words, because the reads need no admin.
const Fail2banNoAnswer Code = "fail2ban.no_answer"

// SshdRefused carries what the SSH daemon said when it could not read its
// settings or refused them, which can quote its files.
const SshdRefused Code = "sshd.refused"

// NPMCertificateFailed ends a certificate request that the certificate
// authority refused, after which nothing is in doubt.
const NPMCertificateFailed Code = "npm.certificate_failed"

// DockerImageGone refuses an update's rollback or undo whose recorded image
// is no longer on the host.
const DockerImageGone Code = "docker.image_gone"

// DockerComposeConfigChanged refuses an image update of a Compose project
// whose configuration differs from the one its containers run with.
const DockerComposeConfigChanged Code = "docker.compose_config_changed"

// Codes of a call that the Docker Engine refused or could not finish.
const (
	// DockerFailed carries Docker's own words, see AdminDetail.
	DockerFailed Code = "docker.failed"
	// DockerContainerLog is no error of its own: in the text of one, it stands
	// before what a container wrote to its log, see AdminsOnly.
	DockerContainerLog Code = "docker.container_log"
	// DockerNotPossible is for a cause that Darkpanel knows and words itself.
	DockerNotPossible Code = "docker.not_possible"
)

// Codes of what a container registry answered the host's Docker Engine. No
// detail holds the registry's own words, which may repeat a password.
const (
	// DockerRegistryRefused: the registry does not take a sign-in, or keeps an
	// image from whoever asked.
	DockerRegistryRefused Code = "docker.registry_refused"
	// DockerRegistryUnreachable: no answer of the registry's that decides
	// anything, for now.
	DockerRegistryUnreachable Code = "docker.registry_unreachable"
	// DockerRegistryInvalid: what answered is no container registry.
	DockerRegistryInvalid Code = "docker.registry_invalid"
	// DockerPullFailed: the registry has the image, or has nothing to do with it,
	// and Docker on the host could not take it.
	DockerPullFailed Code = "docker.pull_failed"
)

type info struct {
	status int
	title  string
}

var registry = map[Code]info{
	InvalidJSON:            {http.StatusBadRequest, "Invalid JSON"},
	InvalidInput:           {http.StatusUnprocessableEntity, "Invalid input"},
	TooLarge:               {http.StatusRequestEntityTooLarge, "Request too large"},
	UnsupportedMediaType:   {http.StatusUnsupportedMediaType, "Unsupported media type"},
	MethodNotAllowed:       {http.StatusMethodNotAllowed, "Method not allowed"},
	AuthRequired:           {http.StatusUnauthorized, "Authentication required"},
	InvalidCredentials:     {http.StatusUnauthorized, "Invalid credentials"},
	RateLimited:            {http.StatusTooManyRequests, "Too many attempts"},
	EnrollmentExpired:      {http.StatusGone, "Enrollment link expired"},
	NoLinkedUser:           {http.StatusForbidden, "No linked user"},
	MethodOff:              {http.StatusForbidden, "Sign-in method off"},
	CSRF:                   {http.StatusForbidden, "CSRF token missing or invalid"},
	Forbidden:              {http.StatusForbidden, "Forbidden"},
	NotFound:               {http.StatusNotFound, "Not found"},
	ActionUnknown:          {http.StatusNotFound, "Unknown action"},
	ModuleUnavailable:      {http.StatusConflict, "Module unavailable"},
	PlanNotFound:           {http.StatusNotFound, "Plan not found"},
	PlanExpired:            {http.StatusGone, "Plan expired"},
	PlanStateChanged:       {http.StatusConflict, "State changed since the plan"},
	PlanPrincipalMismatch:  {http.StatusForbidden, "Plan belongs to another principal"},
	PlanConfirmationNeeded: {http.StatusUnprocessableEntity, "Confirmation required"},
	PlanGuardFailed:        {http.StatusConflict, "Guard failed"},
	ChangeNotFound:         {http.StatusNotFound, "Change not found"},
	ChangeNotPending:       {http.StatusConflict, "Change is not pending"},
	ChangeAmbiguous:        {http.StatusConflict, "Several hosts claim the change"},
	LockHeld:               {http.StatusLocked, "Resource locked by another change"},
	Internal:               {http.StatusInternalServerError, "Internal error"},
	Unavailable:            {http.StatusServiceUnavailable, "Unavailable"},
	ChangeRevertFailed:     {http.StatusInternalServerError, "Revert failed"},
	ExecOutputTooLarge:     {http.StatusInternalServerError, "Command output too large"},
	ExecEnvRefused:         {http.StatusInternalServerError, "Environment variable refused"},
	FilesMarkersBad:        {http.StatusInternalServerError, "Invalid DARKPANEL markers"},
	JournalOverflow:        {http.StatusInternalServerError, "Journal overflow"},
	JournalPutBack:         {http.StatusInternalServerError, "Host put back to an older image"},
	NeedsRepair:            {http.StatusConflict, "Change needs repair"},
	Recovering:             {http.StatusConflict, "Recovery in progress"},
	UndoConflict:           {http.StatusConflict, "Undo window closed"},
	ChangeBusy:             {http.StatusConflict, "Change busy"},
	Uninstalling:           {http.StatusConflict, "Host is being uninstalled"},
	StreamLimit:            {http.StatusTooManyRequests, "Too many streams"},
	StepUpRequired:         {http.StatusForbidden, "Authenticator code required"},
	StepUpUnavailable:      {http.StatusForbidden, "Step-up unavailable"},
	StepUpWait:             {http.StatusConflict, "Wait for the next code"},
	ChildFailed:            {http.StatusInternalServerError, "A composite step failed"},
	DeadlineExceeded:       {http.StatusGatewayTimeout, "Action deadline exceeded"},

	// A host whose agent has no live session may answer later unchanged.
	HostOffline:              {http.StatusServiceUnavailable, "Host offline"},
	HostNoAnswer:             {http.StatusGatewayTimeout, "Host does not answer"},
	HostVersionUnsupported:   {http.StatusConflict, "Agent version unsupported"},
	AgentNotEnrolled:         {http.StatusConflict, "Agent not enrolled"},
	EnrollTokenInvalid:       {http.StatusForbidden, "Invalid enrollment token"},
	EnrollRateLimited:        {http.StatusTooManyRequests, "Too many enrollment attempts"},
	UpdateInProgress:         {http.StatusConflict, "Update in progress"},
	UpdateUnconfirmedChanges: {http.StatusConflict, "Unconfirmed changes"},
	UpdateDowngradeRefused:   {http.StatusConflict, "Downgrade refused"},
	UpdateNotFound:           {http.StatusNotFound, "Release not found"},
	UpdateIndexUnavailable:   {http.StatusConflict, "Release index unavailable"},
	UpdateNothingToRollBack:  {http.StatusConflict, "Nothing to roll back"},
	RolloutInProgress:        {http.StatusConflict, "Rollout in progress"},
	UpdateSignatureInvalid:   {http.StatusInternalServerError, "Release signature invalid"},
	UpdatePrevMismatch:       {http.StatusInternalServerError, "Previous binary does not match"},
	UpdateInterrupted:        {http.StatusInternalServerError, "Update interrupted"},

	FirewallManualRequired:           {http.StatusConflict, "Manual action required"},
	FirewallUnsupportedIntegration:   {http.StatusConflict, "Docker integration unsupported"},
	FirewallUnsupportedConfiguration: {http.StatusConflict, "Firewall configuration unsupported"},
	FirewallPredictionMismatch:       {http.StatusInternalServerError, "Firewall state differs from the prediction"},
	FirewallDockerUserInUse:          {http.StatusConflict, "DOCKER-USER holds foreign rules"},
	DockerEngineUnavailable:          {http.StatusServiceUnavailable, "Docker Engine unavailable"},
	DockerInUse:                      {http.StatusConflict, "In use"},
	ServicesProtected:                {http.StatusConflict, "Protected unit"},
	ServicesRefused:                  {http.StatusConflict, "Refused by systemd"},
	ServicesNotPossible:              {http.StatusConflict, "Not possible for this unit"},
	ServicesUnitFailed:               {http.StatusConflict, "The unit failed"},
	ServicesStillRunning:             {http.StatusConflict, "systemd has not finished yet"},
	ConsoleLimit:                     {http.StatusTooManyRequests, "Console limit reached"},
	FilesConflict:                    {http.StatusConflict, "Changed on the host"},
	FilesNotText:                     {http.StatusUnprocessableEntity, "Not a text file"},
	DockerOwned:                      {http.StatusConflict, "Owned by a Darkpanel module"},
	DockerComposeUnavailable:         {http.StatusConflict, "Compose unavailable or project refused"},
	TailscaleUnavailable:             {http.StatusServiceUnavailable, "Tailscale unavailable"},
	TailscaleRepoConflict:            {http.StatusConflict, "Conflicting Tailscale repository"},
	TailscalePackagePresent:          {http.StatusConflict, "Tailscale already installed"},
	TailscalePackageHeld:             {http.StatusConflict, "Tailscale package held"},
	TailscalePinFailed:               {http.StatusInternalServerError, "Tailscale pin failed"},
	TailnetPolicyConflict:            {http.StatusConflict, "Policy changed since the plan"},
	TailnetPolicyInvalid:             {http.StatusUnprocessableEntity, "Policy invalid"},
	CloudNotConnected:                {http.StatusConflict, "Account not connected"},
	CloudAuthFailed:                  {http.StatusBadGateway, "Provider rejected the credentials"},
	CloudPermissionMissing:           {http.StatusBadGateway, "Provider permission missing"},
	CloudRateLimited:                 {http.StatusServiceUnavailable, "Provider rate limit"},
	CloudUnavailable:                 {http.StatusServiceUnavailable, "Provider unavailable"},
	CloudUncertainOutcome:            {http.StatusGatewayTimeout, "Provider outcome uncertain"},
	CloudConflict:                    {http.StatusConflict, "Provider state changed"},
	CloudCleanupPending:              {http.StatusConflict, "Cleanup pending on the account"},
	NPMUnhealthy:                     {http.StatusServiceUnavailable, "Nginx Proxy Manager unhealthy"},
	NPMNotPublic:                     {http.StatusConflict, "Host not publicly reachable"},
	NPMSetupFailed:                   {http.StatusInternalServerError, "Nginx Proxy Manager setup failed"},
	NPMReserved:                      {http.StatusConflict, "Reserved by an exposure"},
	NPMForwardUnanswered:             {http.StatusConflict, "Forward host has no answer"},
	NPMForwardUnresolved:             {http.StatusConflict, "Forward host could not be resolved"},
	NPMUnsupportedTarget:             {http.StatusUnprocessableEntity, "Unsupported proxy target"},
	CloudflareReserved:               {http.StatusConflict, "Reserved by an exposure"},
	CloudflareUnsupportedTarget:      {http.StatusUnprocessableEntity, "Unsupported tunnel target"},
	CloudflareConnectorMissing:       {http.StatusConflict, "No connector for the tunnel on this host"},
	CloudflareRecordLocked:           {http.StatusConflict, "Record cannot be changed here"},
	CloudflareRecordQuota:            {http.StatusConflict, "Record quota used up"},
	DERPRegionTaken:                  {http.StatusConflict, "DERP region id taken"},
	DERPPortInUse:                    {http.StatusConflict, "Port in use"},
	DERPVerifyFailed:                 {http.StatusInternalServerError, "DERP verification failed"},
	DERPNotReady:                     {http.StatusConflict, "DERP server not ready"},
	DERPNoFallback:                   {http.StatusConflict, "No other reachable DERP region"},
	PanelTOTPIncomplete:              {http.StatusConflict, "TOTP not enrolled for every user"},
	PanelAlreadyExposed:              {http.StatusConflict, "Panel already exposed"},
	PanelWrongHost:                   {http.StatusUnprocessableEntity, "Not the controller's host"},
	PanelNotExposed:                  {http.StatusNotFound, "Panel not exposed"},
	Quarantined:                      {http.StatusConflict, "Controller in restore quarantine"},
	UserLastAdmin:                    {http.StatusConflict, "Last active admin"},
	GroupInUse:                       {http.StatusConflict, "Host group in use"},
	SystemAptBusy:                    {http.StatusConflict, "Another package manager is running"},
	SystemRepoSignature:              {http.StatusConflict, "Repository signature does not verify"},
	SystemDiskFull:                   {http.StatusInsufficientStorage, "Not enough disk space"},
	SystemBrokenPackages:             {http.StatusConflict, "Held or unmet package dependencies"},
	SystemDpkgInterrupted:            {http.StatusConflict, "Package manager was interrupted"},
	SystemPlanStale:                  {http.StatusConflict, "Packages changed since the plan"},
	SystemSimUnparsed:                {http.StatusInternalServerError, "Unrecognised apt output"},
	SystemNameInvalid:                {http.StatusUnprocessableEntity, "Invalid package name"},
	SystemProtectedPackage:           {http.StatusConflict, "Protected package"},
	SystemRemovalRefused:             {http.StatusConflict, "Removal refused"},
	SystemUnattendedAbsent:           {http.StatusConflict, "unattended-upgrades is not installed"},
	SystemSettingOverridden:          {http.StatusConflict, "Another file decides this setting"},
	SystemChangePending:              {http.StatusConflict, "The host has unfinished work"},
	SystemDockerPresent:              {http.StatusConflict, "Docker already installed"},
	SystemDockerRepoConflict:         {http.StatusConflict, "Conflicting Docker repository"},
	SystemDockerKeyring:              {http.StatusConflict, "Conflicting Docker keyring"},
	SystemDockerLabelled:             {http.StatusConflict, "Docker runs Darkpanel-managed resources"},
	SystemFirewallPending:            {http.StatusConflict, "Firewall change pending"},
	SystemFirewallIntegrationOn:      {http.StatusConflict, "Firewall Docker integration is on"},
	SystemFirewallFlagMismatch:       {http.StatusConflict, "Firewall integration differs from the host"},
	SystemPurgeRefused:               {http.StatusConflict, "Purge refused"},
	SystemLogindRefused:              {http.StatusConflict, "Reboot refused by logind"},
	SystemAptFailed:                  {http.StatusInternalServerError, "Package operation failed"},
	ToolsChecksumMismatch:            {http.StatusBadGateway, "Downloaded tool does not match its pin"},
	ToolsDownloadFailed:              {http.StatusBadGateway, "Tool download failed"},
	BackupsSSHMissing:                {http.StatusConflict, "SSH client missing"},
	BackupsRepoExists:                {http.StatusConflict, "Repository already exists"},
	BackupsRepoInUse:                 {http.StatusConflict, "Repository in use"},
	BackupsWrongPassword:             {http.StatusConflict, "Wrong repository password"},
	BackupsRunning:                   {http.StatusConflict, "Backup already running"},
	BackupsBusy:                      {http.StatusConflict, "Backups busy"},
	BackupsNoSpace:                   {http.StatusInsufficientStorage, "Not enough space"},
	BackupsDestinationInUse:          {http.StatusConflict, "Destination in use"},
	BackupsSourceRefused:             {http.StatusUnprocessableEntity, "Backup source refused"},
	BackupsWithheld:                  {http.StatusConflict, "Credentials withheld"},
	BackupsInterrupted:               {http.StatusConflict, "Backup run interrupted"},
	BackupsKitRefused:                {http.StatusConflict, "Recovery kit refused"},
	BackupsResticFailed:              {http.StatusConflict, "restic failed"},
	BackupsSuperuserNeeded:           {http.StatusUnprocessableEntity, "Superuser rights needed"},
	BackupsLoadRefused:               {http.StatusConflict, "Dump cannot be loaded"},
	DatabasesVolumeExists:            {http.StatusConflict, "Data volume already exists"},
	DatabasesUserOwnsObjects:         {http.StatusConflict, "Database user owns objects"},
	DatabasesUserHasRights:           {http.StatusConflict, "Database user has other rights"},
	DatabasesSystemDatabase:          {http.StatusUnprocessableEntity, "System database"},
	DatabasesNameUnsupported:         {http.StatusUnprocessableEntity, "Name not supported"},
	DatabasesNotReady:                {http.StatusConflict, "Database instance not ready"},
	DatabasesEngineRefused:           {http.StatusConflict, "The database engine refused a statement"},
	StacksNameTaken:                  {http.StatusConflict, "Stack name taken"},
	StacksURLRefused:                 {http.StatusUnprocessableEntity, "Repository URL refused"},
	StacksUndoRefused:                {http.StatusConflict, "Undo refused"},
	StacksEnvUnencodable:             {http.StatusUnprocessableEntity, "Env value cannot be written"},
	StacksSSHMissing:                 {http.StatusConflict, "SSH client missing"},
	StacksRestricted:                 {http.StatusUnprocessableEntity, "Refused by the untrusted stack policy"},
	BaselineNotRunning:               {http.StatusConflict, "Security checks are not running"},
	BaselineFindingChanged:           {http.StatusConflict, "The finding has changed"},
	MonitorsLimit:                    {http.StatusConflict, "Monitor limit reached"},
	MonitorsNotRunning:               {http.StatusConflict, "Checks are not running"},
	MonitorsUndoRefused:              {http.StatusConflict, "Undo refused"},
	WireGuardUnsupported:             {http.StatusConflict, "WireGuard not supported"},
	WireGuardRangeInUse:              {http.StatusConflict, "Address range in use"},
	WireGuardPortInUse:               {http.StatusConflict, "Port in use"},
	WireGuardNameInUse:               {http.StatusConflict, "Name in use"},
	WireGuardAgentPath:               {http.StatusConflict, "The controller is reached through this network"},
	WireGuardAgentsUnknown:           {http.StatusServiceUnavailable, "Connected agents not known"},
	WireGuardNotReady:                {http.StatusConflict, "Host not set up yet"},
	WireGuardLimitReached:            {http.StatusConflict, "Limit reached"},
	HeadscaleNotDeployed:             {http.StatusConflict, "No Headscale server"},
	HeadscaleAlreadyDeployed:         {http.StatusConflict, "Headscale already deployed"},
	HeadscaleDataExists:              {http.StatusConflict, "Headscale data exists"},
	HeadscaleDataMissing:             {http.StatusConflict, "Headscale data is gone"},
	HeadscaleNotReady:                {http.StatusConflict, "Headscale does not answer"},
	HeadscaleRelaysUnreachable:       {http.StatusConflict, "Relay list out of reach"},
	HeadscaleNameProxied:             {http.StatusConflict, "Name goes through Cloudflare"},
	HeadscaleNameTaken:               {http.StatusConflict, "Name in use"},
	HeadscaleInUse:                   {http.StatusConflict, "Still in use"},
	HeadscaleCodeUnknown:             {http.StatusConflict, "Code not known"},
	HeadscalePolicyChanged:           {http.StatusConflict, "Policy changed"},
	HeadscalePolicyInvalid:           {http.StatusUnprocessableEntity, "Policy invalid"},
	HeadscaleRefused:                 {http.StatusUnprocessableEntity, "Headscale refused the change"},
	TailscaleOtherNetwork:            {http.StatusConflict, "In another network"},
	TailscaleControlUnreachable:      {http.StatusConflict, "Control server out of reach"},
	TailscaleLoginFailed:             {http.StatusConflict, "Sign-in failed"},
	TailscaleClientTooOld:            {http.StatusConflict, "Tailscale too old"},
	TuningSwapFailed:                 {http.StatusConflict, "Swap file not changed"},
	Fail2banRefused:                  {http.StatusConflict, "fail2ban refused"},
	Fail2banNoAnswer:                 {http.StatusConflict, "fail2ban does not answer"},
	SshdRefused:                      {http.StatusConflict, "Refused by sshd"},
	NPMCertificateFailed:             {http.StatusConflict, "Certificate not issued"},
	DockerImageGone:                  {http.StatusConflict, "Recorded image no longer on the host"},
	DockerComposeConfigChanged:       {http.StatusConflict, "Compose configuration changed"},
	DockerFailed:                     {http.StatusConflict, "Refused by Docker"},
	DockerContainerLog:               {http.StatusConflict, "Only an admin of the host reads it"},
	DockerNotPossible:                {http.StatusConflict, "Not possible for Docker"},
	DockerRegistryRefused:            {http.StatusUnprocessableEntity, "Refused by the registry"},
	DockerRegistryUnreachable:        {http.StatusConflict, "Registry not reachable"},
	DockerRegistryInvalid:            {http.StatusUnprocessableEntity, "Not a container registry"},
	DockerPullFailed:                 {http.StatusConflict, "Image not pulled"},
}

// Known reports whether c is in the registry.
func Known(c Code) bool {
	_, ok := registry[c]
	return ok
}

// Answered reports whether c is the answer of whoever was asked. The other
// codes say that he gave none, as one who stops or cannot be reached: what he
// was asked for may be done all the same, or still run.
func (c Code) Answered() bool {
	switch c {
	case Internal, Unavailable, HostOffline, DeadlineExceeded:
		return false
	}
	return true
}

// Status is the HTTP status for c; unknown codes map to 500.
func (c Code) Status() int {
	if i, ok := registry[c]; ok {
		return i.status
	}
	return http.StatusInternalServerError
}

// Known reports whether c is a code of this release.
func (c Code) Known() bool {
	_, ok := registry[c]
	return ok
}

// Title is the short human title used as a problem's "title".
func (c Code) Title() string {
	if i, ok := registry[c]; ok {
		return i.title
	}
	return registry[Internal].title
}

// AdminDetail reports whether an error's detail under c is for admins of the
// host only: it quotes a program, or names what the module's reads show to
// admins only. Everybody else reads the code's title instead, see ForEveryone,
// and so does the controller's log, see Received.
func (c Code) AdminDetail() bool {
	switch c {
	case DatabasesEngineRefused, BackupsSuperuserNeeded:
		return true
	case DockerFailed, DockerContainerLog:
		return true
	case ServicesRefused, TuningSwapFailed, Fail2banRefused, SshdRefused:
		return true
	case SystemAptFailed, SystemAptBusy, SystemDpkgInterrupted, SystemDiskFull, SystemRepoSignature, SystemBrokenPackages, SystemLogindRefused:
		return true
	}
	return strings.HasPrefix(string(c), "headscale.")
}

// ForEveryone is message, the text of an error with codes, as somebody may
// read it who is no admin of the host: the title of a code whose AdminDetail
// is true in place of its words. An error that repeats another one, as a
// composite change repeats that of its step, has it as "<code>: <words>", and
// is cut there.
func ForEveryone(message string, codes ...string) string {
	for _, c := range codes {
		if c := Code(c); c.AdminDetail() {
			return c.Title()
		}
	}
	cut, title := len(message), ""
	for c := range registry {
		if !c.AdminDetail() {
			continue
		}
		if i := strings.Index(message, string(c)+": "); i >= 0 && i < cut {
			cut, title = i, c.Title()
		}
	}
	return message[:cut] + title
}

// AdminsOnly stands in a message before the words of a program that reach admins
// of the host alone: ForEveryone cuts the message there, and ForAdmins takes the
// mark away.
const AdminsOnly = string(DockerContainerLog) + ": "

// ForAdmins is message as an admin of the host reads it.
func ForAdmins(message string) string { return strings.ReplaceAll(message, AdminsOnly, "") }

// FieldError is one validation failure, reported in a problem's "errors".
type FieldError struct {
	Path    string `json:"path"`
	Message string `json:"message"`
}

// Error carries a code to the API boundary. Err is the cause; it is logged but
// never sent to a client.
type Error struct {
	Code   Code
	Detail string
	Fields []FieldError
	Err    error

	received bool
}

// New returns an error with code and a client-safe detail.
func New(code Code, detail string) *Error {
	return &Error{Code: code, Detail: detail}
}

// Received is the error that a host's agent answered. Its text as an error, so
// what the controller logs or adds to a message of its own, leaves out a detail
// that is for admins of the host. The agent's own log, which is for them, has
// it.
func Received(code Code, detail string, fields []FieldError) *Error {
	return &Error{Code: code, Detail: detail, Fields: fields, received: true}
}

// InvalidField refuses the input's field at path, a JSON pointer. The detail
// holds the field and message too: a change's error keeps no field errors.
func InvalidField(path, message string) *Error {
	return &Error{Code: InvalidInput, Detail: strings.TrimPrefix(path, "/") + ": " + message,
		Fields: []FieldError{{Path: path, Message: message}}}
}

// Wrap returns an error with code, a client-safe detail and a hidden cause.
func Wrap(code Code, err error, detail string) *Error {
	return &Error{Code: code, Detail: detail, Err: err}
}

// ForEveryone is e's detail as somebody may read it who is no admin of the
// host.
func (e *Error) ForEveryone() string { return ForEveryone(e.Detail, string(e.Code)) }

func (e *Error) Error() string {
	if e.received {
		return fmt.Sprintf("%s: %s", e.Code, e.ForEveryone())
	}
	if e.Err != nil {
		return fmt.Sprintf("%s: %s: %v", e.Code, e.Detail, e.Err)
	}
	return fmt.Sprintf("%s: %s", e.Code, e.Detail)
}

func (e *Error) Unwrap() error { return e.Err }

// From returns the *Error in err's chain, or an Internal error wrapping err.
func From(err error) *Error {
	var e *Error
	if errors.As(err, &e) {
		return e
	}
	return Wrap(Internal, err, "")
}

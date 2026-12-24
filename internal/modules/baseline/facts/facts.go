// Package facts is what the agent reads of its host for the security check.
// It judges nothing: the rules run on the controller, which decodes the same
// types.
package facts

import "github.com/darkraise/darkpanel/internal/modules/firewall"

// The parts of Facts, named as their JSON keys, in the order they are read.
const (
	PartOS        = "os"
	PartSSH       = "ssh"
	PartAccounts  = "accounts"
	PartKeys      = "keys"
	PartSudo      = "sudo"
	PartApt       = "apt"
	PartPackages  = "packages"
	PartListeners = "listeners"
	PartExposure  = "exposure"
	PartDocker    = "docker"
	PartFiles     = "files"
	PartSecrets   = "secrets"
	PartKernel    = "kernel"
	PartSysctls   = "sysctls"
	PartSetuid    = "setuid"
)

// Parts lists every part of Facts in the order they are read.
func Parts() []string {
	return []string{PartOS, PartSSH, PartAccounts, PartKeys, PartSudo, PartApt, PartPackages, PartListeners, PartExposure,
		PartDocker, PartFiles, PartSecrets, PartKernel, PartSysctls, PartSetuid}
}

// The limits of the read. The controller applies those of the answer again,
// because a host that somebody broke into need not keep them.
const (
	MaxPackages = 128 // names in Input.Packages
	MaxSysctls  = 64  // keys in Input.Sysctls

	MaxBytes      = 1 << 20 // the encoded answer
	MaxAccounts   = 500
	MaxPasswords  = 32 // the accounts sshd is asked about
	MaxKeys       = 500
	MaxListeners  = 500
	MaxContainers = 300
	MaxMounts     = 30 // of one container
	MaxFiles      = 200
	MaxSetuid     = 500
)

// ReasonLate is the Reason of a Gap whose part did not end in its time. The
// page shows it as it stands, and any other reason as what the host could not
// read.
const ReasonLate = "The host did not answer in time."

// Input is the input of baseline.host.facts. The controller names what its
// rules look for, so a later rule set can ask an older agent for more.
type Input struct {
	Packages []string `json:"packages,omitempty" jsonschema:"maxItems=128" jsonschema_description:"Packages to look for among the installed ones; a name may end in * for every name that starts so."`
	Sysctls  []string `json:"sysctls,omitempty" jsonschema:"maxItems=64" jsonschema_description:"Kernel keys to read, such as kernel.randomize_va_space; the * of net.ipv4.conf.*.rp_filter stands for all and for each interface with a default route."`
	Exposure bool     `json:"exposure,omitempty" jsonschema_description:"Read who reaches the host's ports too, for a host whose firewall module does not answer."`
}

// Facts is the output of baseline.host.facts. Each part stands alone: one
// that could not be read is named in Failed and the others count. A key that
// is absent is a part the agent, an older one, does not know.
type Facts struct {
	Failed    []Gap                  `json:"failed" jsonschema_description:"The parts that could not be read."`
	Cut       []string               `json:"cut" jsonschema_description:"The parts whose list reached its limit, so the rest of it is missing."`
	OS        *OS                    `json:"os" jsonschema:"nullable"`
	SSH       *SSH                   `json:"ssh" jsonschema:"nullable"`
	Accounts  []Account              `json:"accounts" jsonschema_description:"The host's accounts, by user id."`
	Keys      *Keys                  `json:"keys" jsonschema:"nullable"`
	Sudo      []SudoRule             `json:"sudo" jsonschema_description:"The sudo rules that allow every command as root on this host, in sudo's order: the last one that names an account decides for it."`
	Apt       *Apt                   `json:"apt" jsonschema:"nullable"`
	Packages  []Package              `json:"packages" jsonschema_description:"The installed packages that were asked for."`
	Listeners []Listener             `json:"listeners" jsonschema_description:"The sockets that wait for connections or datagrams."`
	Exposure  *firewall.ExposureView `json:"exposure" jsonschema:"nullable" jsonschema_description:"Who reaches the host's ports, as firewall.exposure answers it; null when it was not asked for."`
	Docker    *Docker                `json:"docker" jsonschema:"nullable"`
	Files     []File                 `json:"files" jsonschema_description:"Of the files that root runs and the directories above them, those that somebody else owns or can change."`
	Secrets   []File                 `json:"secrets" jsonschema_description:"The files that hold password hashes, sudo's rules and SSH's host keys, with who can read or change them."`
	Setuid    *Setuid                `json:"setuid" jsonschema:"nullable"`
	Kernel    *Kernel                `json:"kernel" jsonschema:"nullable"`
	Sysctls   []Sysctl               `json:"sysctls" jsonschema_description:"The kernel keys that were asked for."`
}

// Gap is a part that could not be read, or not all of it.
type Gap struct {
	Part   string `json:"part"`
	Reason string `json:"reason"`
	Partly bool   `json:"partly,omitempty" jsonschema_description:"What is there counts; the rest is missing."`
}

// OS is the host's system.
type OS struct {
	ID            string `json:"id" jsonschema_description:"debian or ubuntu."`
	Version       string `json:"version" jsonschema_description:"Such as 13 or 24.04."`
	Codename      string `json:"codename" jsonschema_description:"Such as trixie or noble."`
	Container     string `json:"container" jsonschema_description:"The kind of container the host runs in, such as lxc; empty on a machine of its own."`
	Pro           bool   `json:"pro" jsonschema_description:"Ubuntu Pro is attached."`
	UptimeSeconds int64  `json:"uptimeSeconds" jsonschema_description:"How long the kernel has run; for a container, that of the machine around it."`
}

// SSH is what sshd answers when it is asked for its settings.
type SSH struct {
	Installed bool                `json:"installed"`
	Refused   string              `json:"refused,omitempty" jsonschema_description:"Why sshd gave no settings. The agent's log has its own words."`
	Differs   string              `json:"differs,omitempty" jsonschema_description:"Why the running sshd may have other settings than these."`
	Ports     []int               `json:"ports" jsonschema_description:"The TCP ports SSH listens on."`
	Settings  map[string][]string `json:"settings" jsonschema_description:"The settings that sshd prints for a connection that no Match block names: the values of each keyword, one for each line. Keywords that may hold free text are left out, and so is a hostkey whose file does not exist."`
	Passwords []Password          `json:"passwords" jsonschema_description:"The accounts that can sign in from the internet with a password alone, by user id."`
	HostKeys  []HostKey           `json:"hostKeys"`
}

// Password is an account that sshd lets in with a password alone.
type Password struct {
	Account string   `json:"account"`
	Ways    []string `json:"ways" jsonschema:"enum=password,enum=keyboard-interactive"`
	Match   bool     `json:"match" jsonschema_description:"Only a Match block lets it in."`
}

// HostKey is a key the host shows to SSH clients.
type HostKey struct {
	File string `json:"file"`
	Type string `json:"type" jsonschema_description:"Such as ssh-ed25519 or ssh-rsa; empty when the public half of the key could not be read, which leaves the rest of the part whole."`
	Bits int    `json:"bits"`
}

// Account is one account of the host.
type Account struct {
	Name     string   `json:"name"`
	UID      int      `json:"uid"`
	Login    bool     `json:"login" jsonschema_description:"It has a login shell."`
	Expired  bool     `json:"expired"`
	Password string   `json:"password" jsonschema:"enum=none,enum=locked,enum=set" jsonschema_description:"none: the account opens without one; locked: no password opens it."`
	Scheme   string   `json:"scheme" jsonschema_description:"How a set password is stored: yescrypt, gost-yescrypt, scrypt, bcrypt, sha512, sha256, md5, des, nt or other. Empty without one."`
	Groups   []string `json:"groups" jsonschema_description:"Its groups, the primary one among them."`
}

// Keys are the SSH keys that sign in to the host's accounts.
type Keys struct {
	Keys   []Key    `json:"keys" jsonschema_description:"Every RSA and DSA key; keys of other types are not listed."`
	Unread []Unread `json:"unread" jsonschema_description:"The accounts whose keys are not all known."`
}

// Key is one SSH key that signs in to an account.
type Key struct {
	Account     string `json:"account"`
	Type        string `json:"type" jsonschema_description:"ssh-rsa or ssh-dss."`
	Fingerprint string `json:"fingerprint" jsonschema_description:"SHA256:<base64>, as ssh-keygen -l prints it."`
	Bits        int    `json:"bits"`
}

// Unread is an account whose keys are not all known.
type Unread struct {
	Account string `json:"account"`
	Reason  string `json:"reason"`
}

// SudoRule is a sudo rule that allows every command as root.
type SudoRule struct {
	Who      []string `json:"who" jsonschema_description:"Whom it is for: accounts, %groups, #user ids or ALL. The last entry that fits an account decides; one with a ! in front leaves the account out of the rule."`
	File     string   `json:"file"`
	Password bool     `json:"password" jsonschema_description:"sudo asks for a password."`
}

// Apt is what lets apt install without a signature.
type Apt struct {
	Unsigned []string `json:"unsigned" jsonschema_description:"The files with a source whose signature is not checked."`
	Settings []string `json:"settings" jsonschema_description:"The names of the settings that turn the check off for every source."`
}

// Package is an installed package.
type Package struct {
	Name    string `json:"name"`
	Version string `json:"version"`
}

// Listener is a socket that waits for connections or datagrams.
type Listener struct {
	Proto   string `json:"proto" jsonschema:"enum=tcp,enum=udp"`
	Addr    string `json:"addr"`
	Port    int    `json:"port"`
	Process string `json:"process" jsonschema_description:"The programs that hold it, with a comma between them."`
	Own     bool   `json:"own" jsonschema_description:"It is Darkpanel's."`
	Systemd bool   `json:"systemd" jsonschema_description:"systemd holds it too: a socket unit opened it."`
}

// Docker is the host's Docker Engine.
type Docker struct {
	Present    bool        `json:"present" jsonschema_description:"Docker's socket is there."`
	Warned     []string    `json:"warned" jsonschema_description:"The addresses at which Docker itself warns that its API answers without client certificates."`
	Containers []Container `json:"containers" jsonschema_description:"The running containers."`
}

// Container is a running container.
type Container struct {
	Name        string   `json:"name"`
	Image       string   `json:"image"`
	Project     string   `json:"project" jsonschema_description:"Its Compose project; empty for the task of a swarm and for a container of its own."`
	Service     string   `json:"service" jsonschema_description:"Its service in Compose or in a swarm."`
	Made        bool     `json:"made" jsonschema_description:"Docker made its name up."`
	Root        bool     `json:"root" jsonschema_description:"It runs as root."`
	Privileged  bool     `json:"privileged"`
	HostPID     bool     `json:"hostPid" jsonschema_description:"It shares the host's processes."`
	Caps        []string `json:"caps" jsonschema_description:"The capabilities it was given beyond Docker's own."`
	SecurityOpt []string `json:"securityOpt"`
	Mounts      []Mount  `json:"mounts" jsonschema_description:"The paths of the host that it mounts."`
}

// Mount is a path of the host inside a container.
type Mount struct {
	Source   string `json:"source"`
	ReadOnly bool   `json:"readOnly"`
}

// File is a file or directory with who can change it.
type File struct {
	Path    string   `json:"path"`
	Unit    string   `json:"unit,omitempty" jsonschema_description:"The systemd unit that starts it as root."`
	Target  string   `json:"target,omitempty" jsonschema_description:"Where it leads, for a link."`
	Owner   string   `json:"owner" jsonschema_description:"An account, or the user id when no account has it."`
	Group   string   `json:"group" jsonschema_description:"A group, or the group id when no group has it."`
	Members []string `json:"members" jsonschema_description:"The accounts in the group, those whose primary group it is among them."`
	Mode    string   `json:"mode" jsonschema_description:"Four octal digits, such as 0775."`
	Home    bool     `json:"home,omitempty" jsonschema_description:"It is, holds or lies in the home of an account with a login shell."`
}

// Setuid is the search for files that run as root whoever starts them.
type Setuid struct {
	Files      []SetuidFile `json:"files"`
	Unfinished []string     `json:"unfinished" jsonschema_description:"The folders whose search did not end."`
}

// SetuidFile is a file that runs as root whoever starts it.
type SetuidFile struct {
	Path    string `json:"path"`
	Package string `json:"package" jsonschema_description:"The package it belongs to; empty for none."`
}

// Kernel is what the kernel says of itself.
type Kernel struct {
	AppArmor bool `json:"appArmor" jsonschema_description:"AppArmor is on."`
	Profiles int  `json:"profiles" jsonschema_description:"How many AppArmor profiles are loaded."`
	ClockSet bool `json:"clockSet" jsonschema_description:"Something keeps the clock set."`
}

// Sysctl is one kernel key. Its name has slashes, because that of an
// interface may hold a dot.
type Sysctl struct {
	Key       string  `json:"key" jsonschema_description:"Such as kernel/randomize_va_space or net/ipv4/conf/eth0/rp_filter."`
	Interface string  `json:"interface" jsonschema_description:"all or the interface that stands for the * of the key asked for; empty for a key without one."`
	Value     *string `json:"value" jsonschema:"nullable" jsonschema_description:"null when the kernel has no such key."`
}

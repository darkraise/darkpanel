# Threat model

This page is the written threat model of Darkpanel. It states what the product protects, who can act against it, where trust changes hands, and, for each area, the threats, the mitigations that exist and the risk that remains. It is the base of a security review and of the decision which remaining risk to accept.

## Scope

- Covered: the controller, the agents it manages, the modules shipped in v1 (firewall, Docker, Tailscale, tailnet, DERP, Nginx Proxy Manager, Cloudflare, panel exposure, system, notifications, metrics and monitors), the WireGuard networks, the Headscale servers, the host administration modules (services, users, fail2ban, console, jobs and tuning), the security check, the sign-in methods (password and TOTP, OIDC, Tailscale identity), the CLI, the web UI, backup and restore, and the update path.
- Not covered: a compromised root account on a host (the agent runs as root, so a root attacker already holds the host), physical access, and the security of Tailscale, Headscale, Cloudflare, Let's Encrypt and Docker themselves.
- Not covered: a malicious administrator. An admin can do everything an admin may do; the model limits what a lower scope, a stolen credential or a mistake can do.

## Assets

- The controller database `controller.db`: hosts, the audit log, sealed secrets, the sealed private keys of both certificate authorities and quarantine state. Loss of confidentiality exposes sealed values to anyone who also holds the key file; loss of integrity corrupts the fleet's record; loss of availability stops management until a restore.
- The key files `controller.key` and `agent.key`, which seal every secret column. Disclosure opens every sealed value; loss makes the sealed data unreadable unless a backup exists.
- The agent's identity, its key and certificate in the agent's TLS directory. Theft lets an attacker act as that host; loss forces the host to enroll again.
- Sessions, API tokens, password hashes and TOTP secrets. Theft gives the access of the user at the user's scope; only hashes of sessions and tokens are stored.
- Cloud credentials: the Tailscale API key and auth keys, the Cloudflare API token and tunnel tokens. Theft gives the reach of the account token; loss stops the module until it is configured again.
- The Nginx Proxy Manager admin password, its Let's Encrypt private keys and its database. Theft allows changes to every proxy host and impersonation of the proxied sites.
- Container environment values. They often hold application secrets, so disclosure reaches the applications behind them.
- The users, passwords and tokens with which hosts sign in to container registries. Theft gives every image that the account can read, and more when the token can do more than read.
- Backup files and their passphrases. A backup holds every sealed value, so a stolen backup with a weak passphrase is a full disclosure.
- The reachability of every host, that is, what the firewall allows. A wrong change cuts the operator off or opens a port to the internet.
- The trusted release keys in the binary and the signed release and derper artifacts. Tampering would run attacker code as root on every host that updates.
- The DERP node key. Theft lets an attacker impersonate the relay.
- The private keys of the WireGuard networks on each host, and the controller's list of who is in a network. Whoever has the key of a host can pose as it in the network until the host is revoked; a stranger on the list reaches what the hosts open to the network.
- The Headscale servers: the key to a server's API, its private key and its database, which lie in its volume, in backups and in the copy that an update keeps. Whoever has them admits devices, changes the access rules or poses as the server to every host that joined.
- Notification channel credentials: ntfy topics and tokens, Telegram bot tokens, Discord and webhook URLs, webhook signing keys and SMTP passwords, and the OIDC client secret. Theft lets an attacker post to those destinations or act as Darkpanel at the provider.
- The packages of every managed host and Docker's data on it. A wrong package change removes what keeps the host reachable or bootable; a purge deletes every container, image and volume.
- Root on every host where the console or jobs module is on, and the login accounts and SSH configuration of every host. A misuse of the console or a job is a root action; a wrong SSH change locks every account out.
- The monitors: the addresses of services, those inside the network among them, which can hold tokens, and how long each service was up. Disclosure shows what there is to attack; a wrong state hides an outage.
- The security reports: the weaknesses of every host with what was read of it. Disclosure tells an attacker where to begin; a report that is wrong, or a finding accepted without a good reason, leaves a hole open that somebody would have closed.

## Actors

- An unauthenticated network attacker. Reaches only the listeners: the web listeners, the enrollment listener and any exposure the operator created.
- An authenticated user at each scope: `read` sees state, `operate` changes state through declared actions, `admin` also manages users, tokens, secrets and Compose projects.
- A member, a user whose grants give `viewer` (read) or `operator` (operate) on some host groups or on every host. Reaches only those hosts, at most read on the controller's own host, and no fleet-wide data.
- A holder of a stolen session cookie or API token. Has the scope of that credential until it expires or is revoked.
- Hostile web content in an admin's browser, through cross-site requests or script injection. Can only act with what the browser sends automatically.
- The operator, whose mistake, such as a firewall change, can lock them out.
- An unprivileged local user on a managed host. Can plant files and links in places a root process later reads or writes.
- A container workload on a managed Docker host, including one on a network joined through `npm.network.attach`. Reaches what the network reaches, which includes Nginx Proxy Manager on a joined network.
- A compromised agent host. Holds that host's key and can act as that host only.
- A compromised controller. Can send any declared action to every enrolled agent.
- A compromised third party: Nginx Proxy Manager's API, a cloud API or an upstream release. Controls the answers Darkpanel reads from it.

## Trust boundaries

### Browser and controller

- HTTPS listeners on loopback and the Tailscale interface by default, with plain HTTP on 127.0.0.1. An operator can add a plain-HTTP listener on any specific address of the host (`--listen http://<ip>:<port>`, or `--web-listen` at install); across it, passwords, session cookies, CSRF tokens, enrollment tokens, bootstrap bundles, API tokens and tailnet auth keys travel in cleartext, and the installer and the UI footer say so. The certificate comes from `tailscale cert` or the internal web root (ECDSA P-256).
- Cookie sessions (Secure on HTTPS, HttpOnly, SameSite=Strict) plus a CSRF token, and scoped, expiring API tokens. Another program can hold port 8080 of the controller's host, so without a configured URL the CLI there sends its token only to the loopback listener that the controller's systemd unit names, and sends nothing when it cannot read it. Before the first request of a command, at any address, the CLI asks without the token whether a controller answers there, and sends neither the token nor the input when none does (`internal/cli/client.go`). This is against a mistaken address, not against a program that poses as a controller: only TLS tells that one apart. One middleware denies every route that is not on the public list, whatever the method. A strict Content-Security-Policy and the other headers are set by `internal/controller/api/middleware.go`.

### Proxy and controller

- The runtime listeners of a panel exposure accept HTTPS only, on a private bridge address, from one allowed peer address (the proxy).
- One client-address header is read (`X-Darkpanel-Client` for Nginx Proxy Manager, `Cf-Connecting-IP` for a tunnel) and every other forwarded header is ignored. A request whose forwarded protocol is not https is refused, an unsafe request whose Origin is present must match the public host, and revocation is durable.

### Controller and agent

- The agent dials out and opens no port. The link is mutual TLS 1.3 over a yamux session. ALPN `darkpanel-agent/1` requires a client certificate and `darkpanel-enroll/1` serves only enrollment.
- The controller uses its own Ed25519 authority. Controller and agent identities are URI SANs.

### Agent and host

- The agent is root. It runs allowlisted commands with fixed environments, opens files with `openat2` under root-owned directories, and talks to systemd over D-Bus, to the Docker Engine API and to the Tailscale local API.
- The agent socket is root-only and is checked with `SO_PEERCRED`.
- Between the hosts of a WireGuard network each trusts the others as far as its own firewall lets them in. Who they are it takes from the controller.
- A host trusts the control server that it is signed in to with its network, its DNS names, its access rules and, while Tailscale SSH is on, its shells. That server is Tailscale for a tailnet, and a Headscale server for the hosts that joined one.
- A Headscale server runs in a container of its host. The agent asks it over plain HTTP on the bridge between the two, with a key that never leaves the host.

### Controller and cloud APIs

- Outbound HTTPS to the Tailscale and Cloudflare APIs with sealed credentials and 15-second timeouts. Only reads and deletes are retried, and a write whose outcome is uncertain has an explicit procedure.
- Let's Encrypt is reached only through Nginx Proxy Manager on the agent's host.
- Outbound notification requests to ntfy, Telegram, Discord, SMTP servers and webhooks, and OIDC discovery and token requests to the configured provider: 15-second timeouts, no redirects followed, and a provider's response body never reaches an error, a log or the UI.
- The public name of a Headscale server is asked by the controller, and by the agent of a host that is to join. The answers are untrusted.
- The targets of monitors are asked by the agent of the host that checks them, never by the controller: with TCP connections, TLS, HTTP/1.1 and echo requests, at the addresses an admin named and those a redirect leads to. Their answers are untrusted. Besides them only the name servers of that host are asked.

## Areas

### Authentication

#### Threats

- Password guessing and credential stuffing.
- A stolen password, and a replayed or brute-forced TOTP code.
- Session theft, and cross-site request forgery against a cookie session.
- A route that forgets its check, and a lower scope reaching an admin action.
- An attacker erasing their traces.
- A member reaching, or learning the names of, hosts outside its grants, through a per-host route, a controller-side read, a list or the event stream.
- An OIDC account whose email the provider reassigns, or a colliding subject at another issuer, taking over a Darkpanel user.
- A server on the tailnet signing in as the person who owns its node.
- Whoever runs a control server of their own, such as Headscale, giving a device the login of a Darkpanel user.
- A stolen or replayed enrollment link.

#### Mitigations

- Users have argon2id password hashes, and only a bounded number of hashes run at a time. TOTP (RFC 6238) is required to sign in and a code is never accepted twice (`internal/controller/auth`).
- A login rate limit applies a lock by source address and a lock on the pair of user name and source, where the source is the client's IPv4 address or the /64 of its IPv6 address. Behind a runtime listener the source is the client address the listener parsed, not the text the audit log keeps. A flood of new keys cannot clear a running lock (`internal/controller/auth`, `internal/controller/api`).
- Sessions have an idle and an absolute lifetime and only their hash is stored. What an open page reads by itself does not extend the idle one: the page marks its requests once nobody has pressed a key or a button, touched or scrolled for a minute, and a stream never extends it (`web/src/lib/presence.ts`, `internal/controller/api/server.go`). API tokens carry a `read`, `operate` or `admin` scope and an expiry, and only their hash is stored (`internal/controller/auth`).
- One authentication middleware on every listener applies to every method and denies unless the route is public. Cookies are SameSite=Strict and HttpOnly, a CSRF token guards unsafe methods, and runtime listeners check the Origin (`internal/controller/api`).
- Break-glass user commands run only on the controller socket, which is root-only through `SO_PEERCRED` (`internal/controller/api`). The network routes and event stream hide break-glass changes, including the child change ids of composite steps that run a break-glass action (`internal/controller/api`, `internal/controller/server`).
- A member's access is resolved at each request from its grants, a token never exceeds its user, and a host outside the grants answers `request.not_found`, the answer for an unknown host. Every per-host route checks the scope on its host, lists filter in their query, and the event stream drops events of hosts the principal cannot see (`internal/core/access.go`, `internal/controller/api`).
- Every controller-side read declares the host data it returns (`none`, `fleet`, `input` or `filtered`), and a read without a class is served only to fleet principals, so a new read fails closed. A registry test fails for an unclassified read and a leak test reads every class as a member of one host, checking that no other host's id, name or address comes back (`internal/registry/hostdata_test.go`, `internal/controller/api/leak_test.go`).
- OIDC uses the authorization code flow with PKCE, state and nonce in a short-lived signed cookie, and verifies the ID token's signature, issuer, audience, expiry and nonce. A first sign-in links only a verified email an admin set on an existing user, and pins the provider's issuer and subject; later sign-ins match the pin, and changing the email ends it. No user is ever created by a sign-in (`internal/controller/auth/oidc.go`).
- Tailscale identity sign-in runs only on the Tailscale listener over TLS, never for a proxied request, and reads the peer through the whois of the controller host's agent. It refuses tagged and shared-in nodes, the controller itself, and any address of a Darkpanel host, which the controller records from the tailnet source address of each agent session it accepts, never from what the agent reports. A node signs in without a code only once its user typed their TOTP code after Continue as from it, which remembers that node (`core_user_tailnet_devices`); the code step must come from the ticket's own node, re-checks the user's tailnet link and the host table, and refuses a pending user, so Tailscale sign-in never activates an invite. A ticket planted in another browser cannot remember the planting node. It pins the tailnet user id at the first right code, throttles lookups per source and requires a same-origin JSON request to sign in (`internal/controller/auth/tailscale.go`, `internal/controller/auth/devices.go`, `internal/controller/api/tailscale_signin.go`, ADR 0019).
- Tailscale identity takes a person's login only from Tailscale's own control server. The agent names the server that answered, and one of somebody else, or an answer without a name, refuses the sign-in. It names one only while `tailscaled` is connected to it, before and after the lookup: during a move to another server the preferences name the new one at once, while the host is still in the old network and its people are looked up there. When the server changes, every linked tailnet id and every remembered device is deleted, with an entry in the audit log, because an id of one server can belong to somebody else at another (`internal/controller/auth/tailscale.go`, `internal/modules/tailscale/whois.go`).
- An enrollment link holds 32 random bytes, is stored hashed, is single-use, expires after 72 hours and is ended by a new link, a cancel, a disable or a role change; enrollment runs under the per-source budget (`internal/controller/coreactions/enroll.go`). A disabled user is refused by every sign-in method, its sessions and its tokens.
- Every sign-in, refused or not, is audited with its method, and OIDC and the code step count failures on the login limiter (`internal/controller/auth`).
- Every action leaves an audit entry (`internal/controller/audit`), including the rows the system services (the Cloudflare hostname driver and the tailnet key sweep) write, which the audit table accepts because its phase check lists the phases those services use (`internal/core/store/migrations/controller`).

#### Residual risk

- The rate limiter's counters live in memory, so a restart clears them.
- Logins that arrive on a loopback or Tailscale listener, and not through a runtime proxy listener, are exempt from the limiter's refusal of new sources when its table is full, so a flood on a public listener cannot lock the operator out. Anything on the host that forwards traffic to loopback (a reverse proxy, a tunnel) gives its clients the same exemption. Every login still waits in the shared password-hashing queue (`MaxConcurrentHashes = 2`), so a flood of logins on any listener can slow sign-in for everyone: a denial-of-service path that remains.
- TOTP uses SHA-1 because authenticator apps implement it.
- Tailscale identity sign-in trusts the tailnet's own sign-in for a node its user remembered with a TOTP code, unless the method requires the code every time: a user-owned server on the tailnet that is not a Darkpanel host signs in as its owner once the owner entered a code in a browser on it. The design accepts this risk.
- A Darkpanel host whose agent reaches the controller over a LAN or public address is never recorded as a host. If its owner once enters a TOTP code in a browser on that server, root there can Continue as the owner until the device is forgotten (owner, 2026-11-24).
- A host that never reconnects after the upgrade to remembered devices, such as a compromised host blocking its agent, is not recorded again; the same TOTP condition applies.
- An agent reaching the controller's tailnet address through a source-NAT subnet router or a `tailscale serve` proxy on another node records that node's address: that node is refused, which fails safe, and the real host is unrecorded, as above.
- When the controller's host moves to another control server, `tailscaled` counts as connected to it a moment before it has taken in who is in that network: the time to read the server's first answer, and longer in a tailnet with Tailnet Lock. A lookup in just that moment names somebody of the old network under the new server. In 46 moves with eight lookups at a time none did, and nothing that `tailscaled` tells shows the moment.
- While an older binary runs on the new schema, a TOTP reset or a tailnet-login change does not forget that user's devices, and the rows remain after upgrading again; the upgrade note says to forget the devices of any user changed that way.
- OIDC trusts the provider's sign-in in the same way unless the method requires the code; a compromised provider account signs in as its linked user.
- An enrollment link stays usable after an OIDC sign-in activates its user, so that the user can still set a password and code; until the link is used or expires (72 hours), whoever holds it can set that account's password and code. Tailscale sign-in never activates an invite.
- A member's operator grant runs every agent-side action on its hosts except the admin-only ones, so an operator can change those hosts' firewall, packages and containers.
- The web listeners accept TLS 1.2 for browsers; the agent transport requires TLS 1.3.
- An admin whose session and CSRF token are both stolen acts as that admin until the session ends. The accepted risk of a request without an Origin header is listed in Known residual risks.
- A lock on the pair of user name and source gives each source its own attempts against a user name, so an attacker who uses many sources, many IPv6 /64 networks included, makes more guesses than one who uses few. A correct password is still not enough to sign in without a TOTP code.
- Tailscale identity sign-in reads the Tailscale local API's whois answer and the remote address of a request on the Tailscale listener. The whois shape of a tagged and a shared-in node, and that the remote address is the peer's tailnet address, are verified only against recorded fixtures (`internal/modules/tailscale/testdata/whois-*.json`) until the owner runs `TestWhoisAnswerShapes` (`test/harness/whois_test.go`) against a logged-in tailnet. Each host's tailnet source address is recorded at every agent connect over the tailnet and never dropped while the host exists, so sign-in from a recorded host fails closed whether it is online or not (`internal/controller/fleet`, `internal/controller/auth`).

### Agent protocol

#### Threats

- An agent impersonating the controller, and a stolen agent key or certificate.
- Enrollment token theft, guessing or reuse, and a CSR that claims another host's identity.
- A stale or revoked agent staying connected.
- A host offline for a long time losing its identity.
- A downgrade to an unsupported protocol version.
- A host that hides, claims or buries what belongs to other hosts or to the controller, with made-up ids, times or numbers of changes, or by answering nothing.
- A host put back to an older image of its disk, whose journal then repeats numbers that the controller has read, so that what it does next is never recorded.
- A host that fills the controller's disk through its journal.

#### Mitigations

- The two roles use separate authorities and certificates. Every agent pins the controller SAN and the controller requires a host SAN of every agent (`internal/transport`).
- The link is TLS 1.3 with a client certificate and ALPN `darkpanel-agent/1`; an enrollment listener on `darkpanel-enroll/1` serves only enrollment (`internal/transport`).
- An enrollment token holds 128 random bits, is stored hashed, is valid for one hour, is compared in constant time, is consumed atomically, is rate limited and is bound to one host id. The identity the CSR claims is ignored (`internal/controller/fleet`).
- Certificates last one year and are renewed over the live session. Revocation by serial is checked at every handshake and closes the live session (`internal/transport`, `internal/controller/fleet`, `internal/controller/coreactions`, `internal/agent/daemon`).
- The agent listener binds loopback and the Tailscale interface by default, never all interfaces (`internal/controller/listen/agent.go`). The agent dials out to the controller (`internal/agent/daemon/daemon.go`).
- A frozen hello and update path lets an agent outside the version window still be updated (`internal/controller/dispatch`, `internal/controller/coreactions`, `internal/agent/api`).
- The controller goes by no id and no time that a host wrote when something else is at stake. The audit log is in the order in which the controller stored its entries, and each keeps the time its host gave it (`internal/controller/audit/audit.go`). A change belongs to the host the controller sent it to, or whose journal had it. When neither is on record, no host is told which change is looked for, and a change that two hosts name is refused as `change.ambiguous` (`internal/controller/dispatch/changes.go`). What a journal or a list says is the word of one host, so it is looked up each time and never recorded as the owner.
- A caller is allowed to confirm, revert, undo, repair, release or resolve one change of one host and action, and only that one is acted on. When the id is found to be another host's by then, or of another action, the request is refused as `change.ambiguous` (`internal/controller/dispatch/ops.go`). A composite acts on its steps on the hosts it ran them on (`internal/controller/dispatch/children.go`).
- A list of the changes of all hosts gives what only the host itself vouches for at most half of a page, and the page names a host that has more. It leaves out and names a host that answers wrongly or not in time, and nobody's journal waits for another's (`internal/controller/dispatch/changes.go`, `internal/controller/audit/ingest.go`).
- The controller compares what a host's journal holds with what it has of it. When the journal went back, it keeps every entry it has, stores what follows as a new journal of that host, and writes the entry `core.journal.put-back` into the audit log (`internal/controller/audit/ingest.go`).
- A host cannot fill the controller's disk through its journal. The audit log, which nothing deletes, takes 64 MiB from one host at once and 4 MiB an hour after that; beyond it the Hosts page says so, and the host keeps the rest (`internal/controller/audit/room.go`).
- A connected host that does not answer holds up its update rollout, and the rollouts after it, for ten minutes, and then fails with the reason (`internal/controller/rollout/driver.go`).
- A restored controller issues enrollment tokens only in quarantine and only for existing hosts (`internal/controller/backup`).

#### Residual risk

- A stolen agent key acts as that host until it is revoked.
- A compromised controller can send any declared action to every enrolled agent. The declared schemas and the allowlist on the agent limit its power but do not remove it.
- A host offline for longer than a certificate's life must enroll again.
- What a host writes about itself is only as good as the host. The audit log has the changes on a host, and who made them, from that host's journal alone, and root there can leave out, change or make up entries before the controller reads them.
- Hosts that act together can still fill the pages of the list of all changes, half a page each. The list names them, and `--host` lists any other host alone.
- A host that was broken into can still add about 100 MiB a day to the audit log until somebody reads the warning on the Hosts page. An agent keeps 10,000 entries that the controller did not take, so on such a host older ones can be lost.
- A host that learned by other means the id of a change that the controller has no record of can call it its own. The change is then refused until an admin revokes one of the two hosts. While the other one is offline the controller cannot tell, and believes the one that answers.
- A host whose update was sent and that never answers again keeps its rollout draining until an admin cancels it with force: the update may still run.
- The global enrollment budget is shared by every source, so a peer that reaches the agent listener can use it up and delay enrollment. The accepted risk is listed in Known residual risks.

### Command execution

#### Threats

- Argument or option injection, and a binary found through `PATH`.
- An inherited environment.
- A symlink planted by an unprivileged process to redirect a root write.
- A marked block corrupted by hand.
- A parser fed hostile tool output.

#### Mitigations

- The exec provider runs only allowlisted absolute binary paths with a fixed minimal environment. It never uses a shell and runs only argument vectors that a rule for that path accepts, mostly exact vectors. ufw has no `--`, so a value that starts with `-` must never reach it as an argument: the input schema patterns of an address, a port and an interface refuse such a value, and a comment reaches ufw only after the tag prefix `darkpanel:` that every rule a client adds carries, because `withComment` drops the comment of a manual rule that starts with `-` (`internal/platform`, `internal/modules/firewall/model`).
- Input schemas constrain every value that reaches a program (`internal/modules`, `internal/core/lifecycle`).
- The file provider writes only declared paths and marked blocks. It opens the parent with `openat2` and `RESOLVE_NO_SYMLINKS`, requires a root-owned parent that others cannot write, writes through a temporary file and a rename, and refuses duplicated, nested or unterminated markers (`internal/platform`).
- APIs are preferred to tools: the Docker Engine API, the Tailscale local API and systemd over D-Bus. An ownership manifest drives uninstall, Agent modules run programs and write host files only through `internal/platform`; the update path (`internal/update`, `cmd/darkpanel/update.go`) additionally runs the staged or previous Darkpanel binary itself.
- Every parser of tool output and untrusted input is listed in `docs/security/parsers.md` with a fuzz target that `scripts/fuzz.sh` runs.

#### Residual risk

- The agent is root, so a flaw in an allowlisted tool is a root flaw.
- The file provider defends against an unprivileged process, not against root.
- Package scripts run as root when a module installs or pins a package.

### Compose execution

#### Threats

- A Compose file that runs a host program.
- A remote `include` or `extends` reaching Git or an OCI registry.
- A build that starts a host plugin.
- A Compose plugin, or a credential helper, that another user of the host places or replaces and that the root run then starts.
- A project that touches Darkpanel's own objects.
- An image with Compose's labels, which Docker gives to every container of it, that leads a project to Compose files of whoever made the image.
- Hostile Compose output.

#### Mitigations

- Compose files are operator-authored and trusted like any root-run configuration. Darkpanel never writes them, running them is an `admin` action, and the plan says it runs the project's file as root (`internal/modules/docker`).
- Validation requires absolute paths owned by root or the directory's owner with no symlink. A service with a `provider` key, or any key outside the documented set, is refused (`internal/modules/docker/compose_check.go`, `internal/modules/docker/compose/validate.go`).
- Before each run the agent looks for the Compose plugin as the Docker CLI does and takes the first copy, whether Docker's package or an administrator installed it: root's own `docker compose` runs the same. That file must be a regular one, and it and every directory on its path up to `/` root-owned, closed to group and others, and no symlink, so that only root can replace it. The same holds for a plugin directory that is searched earlier and has no copy, and for the directories above it as far as they exist, so that nobody places a copy between the check and the run. One exception: the group `staff` may write in `/usr/local` and `/usr/local/lib`, as Debian set them up to release 11. And the `DOCKER_CONFIG` of the runs may name no plugin directory and no credential helper (`internal/modules/docker/engine/compose_run.go`).
- Both remote loaders are switched off with `COMPOSE_EXPERIMENTAL_GIT_REMOTE=false` and the OCI equivalent, `up` always runs with `--no-build`, and nothing is inherited from the agent's environment: it holds the runner's fixed base, the Darkpanel-owned `DOCKER_CONFIG` and the two remote-loader switches. There is no `HOME`, so Compose reads a path that starts with `~` below the project's directory, and it leads neither to root's files nor to those of `DOCKER_CONFIG` (`internal/platform/exec_rules.go`, `internal/modules/docker/compose_run.go`, `internal/modules/docker/compose`).
- The directory and files of a project are read from the labels of the container that Compose made last. A directory and files that the container's image names count for nothing, unless Compose wrote the image's own ID beside them, which no image can hold, and nor do env files that the image names. When Docker no longer has the image, the labels of its container count only with that ID (`internal/modules/docker/project_files.go`). The paths then pass the checks above, and the plan names them.
- A project named `darkpanel*`, or one that touches an object labelled `darkpanel.module`, is refused with `docker.owned` (`internal/modules/docker/compose_check.go`).
- The resolved configuration is read as strict JSON and fuzzed (`internal/modules/docker/compose`).
- A failed `docker compose config` or run reports its exit status and the command to run on the host to see why, and Compose's stderr reaches no error, change record or log line, because Compose can quote values it resolved from env files. Only the number of a host port that is taken, the name of a container or service that another one waits for, and whether the Docker Engine names one of some common causes, are read from it by fixed patterns (`internal/modules/docker/update/update.go`). The stderr of a failed `up` or `pull` is searched for a registry's refusal or its answer that it has no such image alone, which is then reported in Darkpanel's words, with the registry and the names that the project gives its services (`internal/modules/docker/update`, `internal/modules/docker/registryauth`). The names of variables without a value are read from the warnings of a `docker compose config` that succeeded, by a fixed pattern, and shown in the plan of a stack's deploy or update, never a value: only those that the stack's Compose files write as `${NAME}` or as a whole value, since what follows a `$` inside a word can be a part of a password (`internal/modules/stacks/deploy.go`). A refusal of the resolved configuration names services, object keys and members, never a resolved value (`internal/modules/docker/compose`). A missing `env_file` is named by its path as the project's files write it, and not at all when that path holds a variable.
- `docker.compose.update` needs `operate` alone, and is what an automatic update runs, so it changes the images of the services that run and nothing else: it refuses a service whose configuration, networks, volumes, configs or secrets the project's files declare otherwise than its containers have them, keeps the number of containers of each, and starts no service that was stopped (`internal/modules/docker/compose_services.go`). It compares hashes that cover the values of env files. It hands these values to Compose on its stdin, so none is written to disk, and shows no hash (`internal/modules/docker/compose_update.go`).
- An `up` or a `pull` of some services has their names after `--` on its command line, where Compose takes none for an option, and the exec rule allows no other place for them (`internal/platform/exec_rules.go`).

#### Residual risk

- A Compose file can still mount host paths and start privileged containers, which is root-equivalent by design.
- The key allowlist follows the Compose version installed on the host.
- Where `/usr/local` or `/usr/local/lib` belongs to the group `staff`, its members can place a Compose plugin between the check and the run, which root then starts. They can become root without Darkpanel too, by `/usr/local/sbin`, which comes first on root's `PATH`. The group has no members unless an administrator adds them.
- A Compose plugin that an administrator installed by hand runs in place of the packaged one and gets no update from the host's packages, so a flaw in it stays until somebody replaces it.

### Secret handling and delivery

#### Threats

- A secret in a log, a plan, a journal, an audit row, an error, a process list or shell history.
- The key file leaking.
- A secret shown to a user who should not see it.
- A stolen or tampered backup, and a plaintext copy left on disk.
- A secret surviving in a removed component.

#### Mitigations

- Secret columns are sealed with XChaCha20-Poly1305 under a per-role key file (mode 0600), with the table, column and row id as associated data. The `secret` tag drives sealing and redaction (`internal/core/secret`).
- The CLI takes a secret from a prompt, from standard input or from a JSON input file named with `--input`, and never from a flag; the file's path is on the command line and its content is not (`internal/cli`).
- A reveal action returns one stored secret once, needs `admin`, writes its audit entry before it answers and sets `Cache-Control: no-store`. It is never journaled, cached, relayed through server-sent events or stored in a change, and has no `--local` form (`internal/core/lifecycle/reveal.go`, `internal/controller/api/reveal.go`).
- The logs of containers a Darkpanel module owns, the Cloudflare connector and the Nginx Proxy Manager container, are masked for the secrets Darkpanel placed in them. What a failing health check printed is masked the same way, left out when the secrets cannot be read, and also masked for the values of the container's environment of eight characters or more (`internal/modules/docker/inspect.go`). The logs of other containers pass unchanged (`internal/modules/docker/logsecrets.go`, `internal/modules/cloudflare`, `internal/modules/npm`).
- What the Docker Engine answers when it refuses a call can quote a command line, an environment or a file. A change's error gives a common cause in Darkpanel's own words (`docker.not_possible`). It shows Docker's words (`docker.failed`) to admins of the host only: on one line, cut to 500 characters, without the value of a password, secret or token option and without the user part of a URL. The progress of an image pull, which others follow, leaves them out. The end of a container's log that a failed update or deploy keeps, at most 20 lines of 300 characters, reaches admins of the host only too, without the same values (`internal/platform/dockerapi/refusal.go`, `internal/modules/docker/update/log.go`, `internal/modules/docker/engine/refusal.go`, `internal/controller/api/scope.go`).
- A backup is one archive, framed and sealed with a key derived from the operator's passphrase by argon2id and authenticated to its end so truncation is detected (`internal/controller/backup`). The passphrase is read from the terminal or a root-owned 0600 file (`internal/cli`).
- A restore stages with mode 0600 and gives owner and mode to each staged file through one descriptor that refuses links. A backup keeps its plaintext copy of the database in a private directory that the controller sweeps at startup, opens the copy without following a link, sets its mode 0600 through that descriptor and streams from the same descriptor, and reads the key file with a bound, so a key that grew is refused (`internal/controller/backup`).
- The CLI builds the backup request from the passphrase bytes (`internal/cli`).
- Removing an Nginx Proxy Manager instance deletes its upgrade archives, which hold Let's Encrypt private keys and the NPM database (`internal/modules/npm`).
- An effect document holds a value it only compares as a keyed fingerprint, `hmac-sha256:` followed by the HMAC-SHA-256 of the value under a key derived from the role key, so nobody can check the fingerprint against a guess without that key. A value an undo restores goes into the effect's sealed secret instead. This covers the settings of Nginx Proxy Manager proxy hosts, custom locations included, and the labels of Docker networks and volumes (`internal/modules/npm`, `internal/modules/docker`, `internal/core/lifecycle`).
- Notification channel secrets and the OIDC client secret are write-only inputs, sealed in their rows and never returned; channel reads mask the ntfy topic and the webhook URL, which act as credentials. A notification carries fixed templates of host name, action, change id, state and error code, never an action's input or output (`internal/modules/notify`, `internal/controller/auth`). What one host's journal and answers can send in a day is bounded, so a compromised host cannot flood the channels (`internal/controller/audit/notices.go` and the controller services of `backups`, `docker` and `stacks`).
- Network and volume label values are secret inputs: a plan shows a label's key and whether it is added, changed or removed, and never its value (`internal/modules/docker`).
- Container inspection masks every element of a container's `Cmd`, because an image with an `Entrypoint` makes the first element an argument and not a program. An element of `Entrypoint` keeps the masking rule it had (`internal/modules/docker`).

#### Residual risk

- The key files are readable by the service user and root, so anyone who reads them reads every sealed value.
- A passphrase typed at a terminal passes through a Go string in the terminal reader before it is copied.
- The strength of a backup passphrase is the operator's.
- Losing `controller.key` without a backup loses the sealed data.
- A secret that an application writes to its own container's logs is not masked.

### Firewall

#### Threats

- A change that cuts the operator's SSH session, the panel's path or the agent's link (a lockout).
- A change that cannot be reverted.
- A torn read of a half-applied state.
- Docker publishing a port around UFW, and a rule the operator did not mean to open.
- Docker moving its rules from iptables to nftables, by hand or through an update, so that the rules in `DOCKER-USER` decide nothing any more.
- A packet that carries the mark by which UFW knows what Darkpanel's nftables table lets through, or a rule of another program that sets it.
- The guard itself being wrong.

#### Mitigations

- Darkpanel does not reload an active UFW for rule, logging, container or Docker block changes: UFW applies those commands live and Darkpanel loads its Docker chains atomically per family (`internal/modules/firewall/dockerfw/restore_input.go`).
- A lockout guard predicts the effect of a change on the protected flows and refuses it unless explicitly overridden. It checks the public leg of a panel exposure, the browser to NPM binding, from the exposure's own record: from any internet address, and from the address of the client whose request came through the exposure, whatever its range, to each binding of that client's family. When NPM names one of the host's own addresses as that client (Docker's userland proxy carrying an IPv6 client, or a browser on the host), the real client is unknown, so the guard checks every unicast source of each binding's family other than the host's own addresses, private ranges included, and refuses only a block the change itself adds. A request through an NPM exposure without those bindings fails closed. A firewall step of a composite change is guarded with the client and exposure path of the request that applied or repaired the composite, at its plan and apply, and its snapshot carries them into a revert; the exposure path is the one captured at apply. It evaluates "any internet address" once for each cell of the public unicast space that the ruleset's prefixes and the host's routes cut. A flow to any internet address, the tunnel connector's or tailscaled's, holds only when every cell passes. A flow from any internet address, to the controller listener or to NPM's public binding, fails only on a cell the change itself blocks: a source the loaded rules already drop or reject does not refuse a later change, and the guard does not report it, while a source the guard cannot decide still refuses. A refusal names the first blocked cell. A flow to a wildcard bind is checked on every non-link-local address of its family on every up, non-loopback interface, and an NPM exposure recorded on `[::]:443` is checked on both families. Its IPv6 leg is built on any host with an IPv6 address other than loopback, one with link-local addresses only included, and a source cell whose reply has no route is skipped, so on a host whose only IPv6 addresses are link-local the leg is evaluated for the sources a reply reaches, those of the local link. The guard reads the policy rules: their prefixes cut the cells, and their protocol and port selectors are carried on route lookups (`internal/modules/firewall/predict`, `internal/modules/firewall/eval`, `internal/modules/firewall/guard`, `internal/controller/api`, `internal/modules/panel`).
- A change stays pending until confirmed and the host reverts it by itself after the confirmation timeout (60 seconds by default), so the revert happens even when the client disconnects (`internal/core/lifecycle`, `internal/modules/firewall`).
- A snapshot is taken before every change, and a break-glass rollback and restore through the agent socket work without the controller (`internal/cli`, `internal/modules/firewall`).
- The guard and the exposure view read the peers of every WireGuard interface, whoever made it, because the kernel takes no packet there from an address that no peer may use. A session that comes through the tunnel is checked there alone, the UDP port below it is protected as well, and a session whose tunnel or address is gone protects nothing (`internal/modules/firewall/guard/wireguard.go`, `internal/modules/firewall/exposure`).
- The module holds one read-write lock per instance. Every path that changes UFW's files, the loaded rules or the Docker block takes it for writing, and every status read and plan preparation takes it for reading, so a plan or a status read never sees a state between a file write and the chain load or reload that follows it (`internal/modules/firewall`).
- The Docker integration is a marked block with its own implementation that pins a container's allowance to its published binding (`internal/modules/firewall/dockerfw`).
- Where Docker keeps its rules in nftables, the table `inet darkpanel_docker` decides about every forwarded packet before UFW and Docker do. It can only close: it drops, or marks what may pass, and one line in UFW's rules lets marked packets through. While the table or the line is missing, nothing is forwarded to a container or from one, because the integration needs UFW's default for routed traffic to be deny or reject there. Neither `ufw reload` nor a restart of Docker touches the table, and a unit loads it at boot before Docker. ADR 0025 records the reasons (`internal/modules/firewall/dockerfw/gate.go`, `internal/modules/firewall`).
- The table is loaded in advance when Docker's next start will use nftables, and also on a host that the integration does not support with nftables, because it only closes. A person can have Darkpanel name iptables in Docker's settings, so that no update of Docker moves the host (`internal/modules/firewall/dockerread/start.go`, `internal/modules/firewall/dockerfw/daemonjson.go`).
- The mark is one bit, `0x1000000`. It is not part of a packet on the wire, one that a container sets is lost at the edge of its network namespace, and the table clears it on every forwarded packet first. A host on which another rule uses the bit behind the table is reported as unsupported, with that rule (`internal/modules/firewall/dockerfw`).
- `nft` can load one thing: the text that replaces or removes this one table. The runner checks what the program is to read, line by line, before it starts it, so a `flush ruleset`, an `include` or another table is refused even if a fault in Darkpanel would send it. The text is made of typed addresses, ports and hashes, and of interface names that match a fixed pattern. No name of a container stands in it (`internal/platform/exec_rules.go`, `internal/modules/firewall/dockerfw/gate.go`).
- `/etc/docker/daemon.json` gets one constant line, and only when a person asks for it. No input reaches the file, every other byte of it stays, and Docker checks it before and after. That file, Docker's unit files and its command line can hold the passwords of proxies: only six settings and the name of a file leave the reader, an error names a line and never what stands in it, and Docker's own message about the file is not shown (`internal/modules/firewall/dockerfw/daemonjson.go`, `internal/modules/firewall/dockerread/start.go`).
- A part of Docker's nftables tables that Darkpanel cannot read makes the exposure of a published port unknown, never open or closed. The lockout guard leaves it out before a change and after it, because Darkpanel does not change those tables, and still fails a change that takes away the rule for SSH. Where the unread part may be the rule that sends a port to its container, the guard follows the port by the `docker-proxy` that serves it, and by the lines of Darkpanel's own table: a change that shuts the port of the panel then still fails (`internal/platform/netfilter/nft.go`, `internal/modules/firewall/guard`, `internal/modules/firewall/exposure_resource.go`).
- The exposure view computes reachability per port, and the harness checks it against an external scanner: a full-range TCP scan of the controller's and an agent's internet addresses, IPv4 and IPv6, must find open every port the host's view lists open and no open port the view does not list as open or partial, and every UDP port the agent's view lists is probed. The parsers of UFW files and ruleset output are fuzzed (`internal/modules/firewall`, `internal/modules/firewall/exposure`, `test/harness`).

#### Residual risk

- `ufw default` restarts an active UFW, and enabling, disabling and repairing UFW, a Docker repair whose differences reach outside Darkpanel's chains, and restoring a snapshot, restart it; the built-in policies are ACCEPT for about a second in that window.
- A break-glass process outside the agent is not covered by the lock, because it runs when the agent cannot be reached.
- When the peers of a WireGuard interface cannot be read, it counts as one on which every address may arrive. The guard then refuses more than it has to, and the log says why (`internal/modules/firewall/guard`).
- An overridden guard can still cut the operator off, and the revert timer is the only net.
- Docker network modes the integration cannot protect are reported as unprotected.
- When somebody sets Docker to nftables and restarts the host before Darkpanel's table is loaded, a source that a rule denies reaches a port that the same rules allow to others, from Docker's start until the agent's first pass, or, when a firewall change waits to be repaired, until somebody has repaired it: UFW holds its allowances before the denials. Ports without a rule stay closed. The page and the guide say to wait for the table.
- After `nft flush ruleset`, or a stop or restart of `nftables.service`, no rule of UFW, Docker or Darkpanel is left, and every port of the host is open until a person repairs UFW. The same happens with iptables. With nftables the background task puts Darkpanel's table back within 5 minutes.
- The nftables table sees forwarded packets only. A port that `docker-proxy` serves follows UFW's incoming rules, and is open like every other port of the host while UFW is off.
- Manual rules are shown and never removed.
- UFW keeps one rule for the same traffic, so one typed with `ufw` can take the place of a container rule for a port that `docker-proxy` serves. A denial of a container's port stays effective beside it: Darkpanel puts its own allowances behind a manual denial and its own denials in front of every manual allowance that lets in some of whom they deny. Only a manual allowance in the place of the denial itself lets the denied source in, as the administrator's decision, and the health of the integration names both rules (`internal/modules/firewall/dockerfw/ruleops.go`). Between the `ufw` command and the next pass of the reconcile task, 5 minutes at most, a denied source can get in.
- The cells cover the public unicast space only. `0.0.0.0/8`, `10.0.0.0/8`, `100.64.0.0/10`, `127.0.0.0/8`, `169.254.0.0/16`, `172.16.0.0/12`, `192.0.0.0/24`, `192.0.2.0/24`, `192.168.0.0/16`, `198.18.0.0/15`, `198.51.100.0/24`, `203.0.113.0/24`, `224.0.0.0/4`, `240.0.0.0/4`, `2001:db8::/32` and all IPv6 outside `2000::/3` are left out, so an any-address flow is not protected from or to an address there. A protected flow with a concrete address, such as an SSH session from a private network or the client of a request through an NPM exposure to each binding of its address family when NPM names a non-host address, is checked whatever its range. When NPM names one of the host's addresses, every unicast source of each binding's family other than the host's own addresses is checked, and only a block the change itself adds refuses (`internal/modules/firewall/eval`, `internal/modules/firewall/guard`).
- The guard does not know a reply's destination port, and its route lookups carry no TOS or user. While a policy rule selects by `dport`, `tos` or `uidrange`, or by a firewall mark while a `raw` or `mangle` rule may set one, a missing route no longer skips a source cell that any routing table of the host has a path to, so such a host refuses guarded changes until overridden. A forwarded or outbound flow whose source port is not known is looked up without one, so a policy rule selecting by `sport` does not match that lookup and the guard may evaluate the flow on another route. The guard also does not read `dscp` or flow label selectors, so where a policy rule selecting by `uidrange`, `tos`, `dscp` or flow label moves a protected flow to another route, the guard may evaluate that flow on the route the lookup gives and pass a change that blocks the route it really takes (`internal/modules/firewall/guard`).
- Inside a cell whose longest route is a blackhole, the guard takes any EINVAL from a route lookup as "no route", because the kernel answers a lookup there with EINVAL. An EINVAL there for another reason also skips the cell (`internal/modules/firewall/guard`).
- A check that would cost too much fails closed: more than 65,536 cells, or cells times rules above 10,000,000. About 2,200 bans that can match a protected flow's port, or a full BGP table, refuse guarded changes until overridden. The limit counts neither the addresses and interfaces each cell is probed on nor the comparison of each cell with the route table, so a check under it on a host with many addresses, interfaces or routes can hold the request far longer than the limit suggests (`internal/modules/firewall/guard`).
- A wildcard bind is checked on the host's bridge and tailnet addresses too. A hand-written allowance that names only the uplinks fails the guard of a revert that already had blocked effects, conflicts or a write error. That guard has no before-state, so a block the host already had also fails it, including a drop of port 443 on the IPv6 public leg of an NPM exposure on a host with any IPv6 address other than loopback, link-local only included, and the failure restores the snapshot whole, over unresolved effects, conflicts and manual edits, for a block the change did not cause. For a client NPM names by a host address, the same revert guard fails on any unicast range the host already blocked on the exposure's port. A direct panel client, the client of a request through an NPM exposure, or an agent peer is a concrete source, so its flow is not compared with the rules before the change: while a wildcard panel or agent listener, or a wildcard NPM binding, is allowed only on some of the host's addresses, a guarded change that protects such a flow is refused until overridden, even when the change does not touch those rules (`internal/modules/firewall/guard`).
- On a host whose only IPv6 addresses are link-local, the IPv6 leg of an NPM exposure on `[::]` is probed at the address the reply route to the local link prefers only, not at the host's other link-local addresses (`internal/modules/firewall/guard`).
- The Tailscale link guard gives no flow to the hidden client of an NPM exposure, a tailnet client that Docker's userland proxy carries so that it reaches NPM from one of the host's addresses. Every IPv6 tailnet client is such a client while NPM's networks are IPv4 only, which is the usual path for a MagicDNS name, so a guarded Tailscale change can cut that client off (`internal/modules/tailscale/linkguard.go`).
- The guard protects the NPM path of the client making the request only. Another private or tailnet client of the same exposure is covered only by the any-address flow, which leaves its range out, unless NPM names the requesting client by one of the host's addresses: then every unicast source of the binding's family is checked.
- The leg from Docker's userland proxy to NPM's container is protected for NPM's IPv6 visitors: on the controller's host, a `docker-proxy` that listens on the IPv6 wildcard address of a published NPM port is read for the container address and port its command line names (`-container-ip`, `-container-port`), and the guard checks that relay flow against the rules before the change. It fails closed: when that command line cannot be read, names no container address and port, or the listener is held by a program other than `docker-proxy`, the flow is unknown, so on such a host every guarded change through the exposure is refused until overridden. Verified on Docker 29.9.1 (`test/harness/images.json`), where `docker-proxy` relays `[::]:443` to NPM's `darkpanel-npm` IPv4 address (harness run 43572342394 on Ubuntu 24.04 and 22.04 and Debian 12 and 13). A host with the userland proxy disabled (`"userland-proxy": false`) has no `docker-proxy` to read: its IPv6 path to NPM is unknown to the guard and not covered (`internal/modules/firewall/guard`).
- The harness probes UDP only on the ports the exposure view lists. A scan cannot tell a silent open UDP port from a filtered one, so a UDP listener the view does not list and that answers no probe is not caught (`test/harness`).

### Cloud credentials

#### Threats

- A Tailscale or Cloudflare credential leaking, and a leaked auth key.
- A write sent twice, or lost after it committed.
- Credentials deleted while cloud objects still depend on them.
- An over-privileged token.
- A member, or a token below `admin`, that changes the DNS records of a domain, or that reads them until Cloudflare refuses the owner everything.
- A change of a DNS record that cuts off the panel, the agents or a DERP server, that breaks mail or certificates, or that shows the address of a server hidden behind the proxy.
- A compromised host that claims to dial a name which is not its own, such as `www.example.com`, or that reports a false public address.
- Text in the records of a domain that misleads whoever reads it.
- An input that reaches another URL, or a domain of another account.

#### Mitigations

- Credentials are stored sealed in each module's own table and are write-only through the API, except through secret delivery (`internal/controller/cloud`).
- One HTTP client with 15-second timeouts retries only reads and deletes (`internal/controller/cloud`).
- Every write has a procedure for an uncertain outcome: the effect becomes unresolved and the change `needs_repair`, and nothing settles it automatically or re-sends it blindly (`internal/controller/cloud`, `internal/core/lifecycle`).
- A check of pending cleanup runs before any path deletes a credentials row (`internal/modules/cloudflare`, `internal/modules/tailnet`).
- Every auth key Darkpanel creates is recorded first and swept by description (`internal/modules/tailnet`).
- Connect probes read capabilities and report write capabilities as unverified until a write succeeds. The cloud fakes test every fault (`internal/controller/cloud`).
- Domains and their records are read with access to the whole fleet only, which no member has, and changed with `admin` only. What a change of a record leaves in the history is shown to admins only (`internal/modules/cloudflare`, `internal/controller/api`).
- The audit log names the domain and the record of every change. The effects of the change hold the values before and after, and it can be undone (`internal/controller/audit`, `internal/core/lifecycle`).
- The reads of the Cloudflare module send at most 600 requests in five minutes, half of what Cloudflare allows the user of a token, so they cannot shut the owner out of the account (`internal/modules/cloudflare/dns_limit.go`).
- A change that takes the address away from a name in use, or that puts a name of agents or of a DERP server behind the proxy, is refused without an override. A guard stops one that hits mail, certificates or other names, or that makes a hidden address public, until an admin overrides it (`internal/modules/cloudflare/records`, `internal/controller/server/names.go`).
- One change of a record at a time checks the domain and writes, so that two changes which are harmless alone cannot take a name away together (`internal/modules/cloudflare/dns_gate.go`).
- An agent can claim one name, which is checked as a name. That can only refuse a change, and only while the agent is connected. The refusal and the host's page name the host, and revoking the host ends the claim (`internal/controller/server/names.go`).
- Characters that nobody sees, or that turn the direction of a text, are shown as codes in plans, on the pages and in the effects of a change, and no text of an error from Cloudflare is shown (`internal/modules/cloudflare`, `web/src/modules/cloudflare/dns`, `web/src/lib/visible.ts`).
- The address of the API is a constant, ids are checked and escaped, and a domain has to belong to the connected account (`internal/modules/cloudflare/dns_client.go`).

#### Residual risk

- Cloudflare's configuration `PUT` can overwrite a concurrent write, and nothing detects it.
- An account token holds all the permissions Darkpanel asked for, so its theft is as bad as the module's reach.
- A Tailscale key whose create timed out may exist until the sweep removes it.
- A stolen admin session or token can point a domain or its mail elsewhere. It can expose services and run containers as well; the audit log names every change of a record, and each can be undone.
- A compromised host can report a false public address. The form shows the address beside the host's name, and the plan shows it again.
- A change made at Cloudflare between the check and the write of a DNS record is not noticed.
- A compromised host can also report a DERP server under a name that is not its own, such as `www.example.com`. Changes of that name are then refused until the host is revoked; the refusal names the host (`internal/modules/derp/names.go`).
- Only the web page asks the hosts whether their Nginx Proxy Manager serves a name. A change by the CLI or the API does not say it.
- A check reads one domain. A name in use that gets its address through a CNAME from a record in another domain is not recognised when that record changes.
- An older agent does not say which address it dials. Until it is updated and has connected again, the plans that matter only name its host.
- On an Enterprise domain with advanced name servers, a record below a name takes that name out of the wildcard above it, which the check does not know.
- An account that has switched all proxying off shows its records as proxied, because the token cannot read that setting, so an address that seems hidden is public.

### Exposure

#### Threats

- The panel reachable by the wrong party through a proxy.
- Spoofed client-address or protocol headers.
- Cross-site requests through an exposure.
- Nginx Proxy Manager's admin UI exposed by mistake or unchecked.
- A proxy host that points at the panel or at NPM itself, by address or through a DNS name.
- A local user who creates Nginx Proxy Manager's first administrator before Darkpanel does.
- A compromised NPM exhausting an agent.
- A revoked exposure coming back.

#### Mitigations

- Runtime listeners accept only HTTPS from one allowed peer, read exactly one client header set by a proxy Darkpanel configured (`X-Darkpanel-Client` or `Cf-Connecting-IP`) and ignore `X-Forwarded-For` and `X-Real-IP`. They refuse a request whose forwarded protocol is not https, and refuse an unsafe request whose Origin is not the exposure's public host, compared with the exposure's public host, which is stored in lower case without a trailing dot (`internal/controller/listen`, `internal/controller/api`).
- Login over an exposure requires TOTP and every page shows a banner. Revocation is a durable `revoked` state that is checked on every request and stream and that nothing reverses; `sudo darkpanel panel listener revoke` is the break-glass (`internal/modules/panel`, `internal/controller/api`, `internal/controller/listen`, `web/src/modules/panel/banner.tsx`).
- NPM's admin port 81 is published on 127.0.0.1 only, and its HTTPS exposure is an opt-in action. The banner warns about it on every page, and, because it reads the list again, also about each enrolled host whose status could not be read (`unreadable`) and about a failed read (`web/src/modules/npm/banner.tsx`, `internal/modules/npm`).
- Outside the admin-exposure composite, a proxy host may not forward to any port of NPM's own container names or addresses, or to the panel gateway; the refusal is `npm.reserved`, and port 81 stays allowed inside that composite. A forward host that is a DNS name is resolved at plan and again at apply: a name that a container on one of NPM's networks answers to takes that container's addresses from Docker, any other name is resolved on the agent's host; every answer is checked as an address, a name with no answer is invalid input, and a set of answers that changed between the two is refused as `plan.state_changed`. The undo of a proxy host's update or removal checks the host's forward host that way and each custom location it can check (`internal/modules/npm/proxy`, `internal/modules/npm`).
- Attaching NPM to a network, undoing a detach, and upgrading NPM are refused with `npm.reserved` while a proxy host or custom location forwards to an address NPM could take on a network it joins: the static address it asks for, or a free address of the network's pool when the Engine picks one. Each is refused with `npm.unhealthy` when NPM's API cannot list the proxy hosts, with a detail naming the failure class: an HTTP status, an answer that did not decode, or no answer; a plan-time refusal shows a 5xx code's title only. An upgrade lists the proxy hosts before and again after it pulls the image, checks every network the old container is on and `darkpanel-npm` even when NPM has left it, and counts the addresses NPM holds as free; the second check comes before anything is journaled or stopped. A forward host is read up to its first `/`; a name is resolved as for a proxy host, all names under one deadline, and a name with no answer is not counted, while a lookup that gets no answer refuses the attach or upgrade with `npm.forward_unresolved` (409), whose detail names the proxy host or location and its forward host. Only enabled proxy hosts are checked. The Engine's reserved network and broadcast addresses are not counted as ones NPM could take. Right before the connect, the attach and the undo of a detach read the forward targets and then the network, refuse a network that is not a user-defined bridge with `npm.unsupported_target`, and connect by the id of the network they read. A connect the Engine refuses is followed by an inspection of NPM: NPM not on the network, or an inspection that fails, refuses with the Engine's refusal, which changed nothing; NPM found on it is a join this change did not make, taken as one that was already there (see Residual risk) (`internal/modules/npm/network_claims.go`, `internal/modules/npm/instance_upgrade.go`).
- Attaching NPM to a network and undoing a detach reload nginx before and after the join. nginx is reloaded by `docker exec` in `darkpanel-npm`, as NPM's own user (`PUID:PGID`, or root when the image sets neither): `nginx -t -g "error_log off;"`, then `nginx -s reload`, each confirmed by its exit code, and the reload confirmed by a new worker of the nginx master, one not running just before the signal, in the Engine's process listing of the container, all within 10 seconds. An exec whose call gave up at the deadline, or whose start or inspection answer was lost, is kept as pending, and no later reload starts until the Engine reports its exit code or no longer knows it, or until 2 minutes after it was recorded; an exec the Engine reports not running with no exit code has not started and stays pending. Nothing is written to NPM, no proxy host is renamed or overwritten, and the output of `nginx -t` is never read. A first reload that is not confirmed refuses the join before NPM connects: with `npm.reserved` when nginx's configuration test failed, with `npm.unhealthy` for any other failure. The test fails while a custom location forwards to a static name with no answer, and the refusal then is `npm.forward_unanswered` and names the location and its forward host. After the join, an address NPM took that a proxy host or custom location forwards to, by address or through a name, disconnects NPM again and refuses with `npm.reserved`, and a second reload that is not confirmed disconnects it and refuses as the first does; when that disconnect fails, the change is left for repair. The reloads make nginx resolve the custom locations' static `proxy_pass` names again with NPM on the network; a proxy host's own forward host is resolved by nginx per request with a 10-second cache, so it follows the new answers within 10 seconds of a join without a reload (`internal/modules/npm/nginx_exec.go`, `internal/modules/npm/nginx_reload.go`, `internal/modules/npm/network_claims.go`).
- Every start of an NPM container that Darkpanel makes is verified right after it, before NPM's API is waited for: the upgrade's new container, the original restored by a rollback, an undo or a recovery, and the original restarted by a rollback or a recovery that never removed it. The addresses the container holds on each network are compared with the forward targets the upgrade recorded at its check after the pull, literal addresses first and then the names resolved again (up to 6 seconds). A hit takes the container off that network. In the upgrade the hit fails the upgrade with `npm.reserved` and rolls it back; in a rollback, an undo or a recovery the original stays up without that network, which is named in the upgrade's recorded result and, for a failed upgrade, in its error. A hit on `darkpanel-npm`, which NPM must not leave, fails the start without a disconnect, and a hit whose disconnect fails stops the container. An upgrade row written before the list was kept has none: its start reads the targets through NPM's API once it answers, within 120 seconds, and otherwise leaves the container running and the change for repair, its addresses unverified (`internal/modules/npm/instance_upgrade.go`, `internal/modules/npm/upgrade_recover.go`).
- The undo of a finished upgrade first makes the original image available and then checks, as an upgrade does, that the original recreated from the upgrade's record could take no forwarded address on `darkpanel-npm` or the networks it was on, counting the upgraded container's addresses as free; a network of the original that no longer exists refuses with `not_found`. Every refusal changes nothing, and NPM keeps running the upgraded container. The targets are read through NPM's API only while the container named `darkpanel-npm` is the upgraded one, the container the instance row names. When it is missing or another container, as after an undo cut off once the restore removed the upgraded container, the check uses the target list the upgrade recorded and counts that other container's addresses as free; an upgrade row written before that list was kept is not checked before the restore, and the verification after the start reads its targets through NPM's API (`internal/modules/npm/upgrade_recover.go`).
- The undo of a proxy host restores a custom location it cannot check, and still refuses one it can show is reserved (`internal/modules/npm/proxyhost_edit.go`).
- The agent's NPM client limits the size of every answer and drains refusals. It keeps only the status and an allowlisted error code of a refusal, and only the method, the path and a fixed reason of a request that got no usable answer or a 2xx answer that did not decode, so NPM's text never reaches an error, a log line or a change record (`internal/modules/npm/npmapi`).
- The public check honours the sources a Docker binding denies (`internal/modules/npm`).
- Each runtime listener keeps its own TLS session tickets, so a session resumed on one listener is not accepted by another (`internal/controller/listen`).
- When the creation of NPM's first administrator finds one that Darkpanel did not create, or fails before NPM accepted it for any reason but a 400 answer (a refusal, a server error, no answer, NPM not answering within 120 seconds, or the change cancelled first), the deploy stops and removes the container, the data volumes and the network it created before it fails (`internal/modules/npm`).

#### Residual risk

- A forward host that is a DNS name and is re-pointed after it was applied is checked again only by the passes of `npm.reconcile`, which compare the addresses NPM holds with its answers, so a name re-pointed to the panel gateway is not checked again, and nginx in NPM's container may resolve a name differently from the agent's host. The accepted risk is listed in Known residual risks.
- A container on a network joined through the NPM attach action shares that network with NPM and reaches its admin login on port 81 and its API on port 3000 inside the container; the admin password is 32 random bytes.
- NPM's addresses can still change at a start Darkpanel does not make, by the restart policy `unless-stopped` or a restart of the Engine or the host. Whether Docker keeps an address that is not static across such a restart is unknown; if it does not, NPM can take a free address a proxy host already forwards to. The background task `npm.reconcile` checks it at the agent's start, every 5 minutes, and on each `start` event of `darkpanel-npm` and each `connect` event of it to a network: a pass that finds NPM holding an address an enabled proxy host or custom location forwards to takes NPM off that network and reloads nginx, through an `npm.instance.reconcile` change that names the network and its claimants; a reload that fails after the disconnect fails that change, and the next pass, which finds no hit, does not retry it; a disconnect that fails stops NPM, and a hit on `darkpanel-npm` leaves NPM running and fails with `npm.reserved`. Its limits: after a `start` event NPM's API does not answer for up to 120 seconds, so the first pass that can list the proxy hosts comes up to one backoff step after it first answers; a pass skipped because the `npm` lock is held waits the full 5 minutes, and a change left in `needs_repair` keeps the `npm` lock without limit, during which no pass runs; a name re-pointed to one of NPM's addresses takes NPM off that network at the first pass whose lookups answer, so the accepted DNS risk now acts unattended (only a pass whose hits are all on `darkpanel-npm` is remembered and not applied again); while a lookup of a forwarded name fails, a pass compares only the literal addresses (a definite not-found drops only that name, and the others keep their answers); when the change's own lookups fail and it finds no literal hit, it refuses with `npm.forward_unresolved`, and hits whose change failed that way twice in a row are applied again at most once every 5 minutes, so such a hit can stay up to 5 minutes longer; every reconcile change raises the `npm` epoch and so closes the undo window of the last npm change; and every pass logs in to NPM once, about 288 logins a day. The owner accepted this at the spec review of 2026-11-15 (U3). A proxy-host listing larger than 4 MiB fails, so every pass then fails while the guards refuse; the owner accepted this on 2026-11-15 (w12i). The rollback of a failed upgrade and recovery run no check that refuses before they act, because a rollback that refused would leave NPM down; they verify the started container instead.
- Between a start Darkpanel makes and the inspection that follows it, NPM holds whatever addresses the Engine gave it. Darkpanel chooses that moment, so no caller can stretch it for a literal address. For an attach, and the undo of a detach, the exposure is held to the interval from the connect until the disconnect that follows the inspection, with no listing or lookup inside it; the disconnect is bounded at 10 seconds, while the connect's answer and the inspection before it run under the change's apply deadline, so a slow Engine stretches the interval, and a caller who frees a forwarded address between the network's re-read and the connect can repeat it by retrying. The owner accepted this at the spec review of 2026-11-15 (U2). When a connect's answer is lost and the one inspection after it fails or does not yet show NPM on the network, a connect the Engine finishes afterwards leaves NPM joined unchecked and the change for repair, which keeps the `npm` lock, so no reconcile pass runs until the repair; the owner accepted this on 2026-11-15 (w12i). A disabled proxy host that an NPM administrator enables while it forwards to an address NPM holds is caught by the next reconcile pass, normally within 5 minutes; a pass skipped for a held lock, or failing, waits longer. A forwarded name that had no answer at the upgrade's check after the pull is not recorded, so a name that starts answering with one of the new container's addresses before the start is not compared.
- Workers of nginx's old configuration finish the requests they accepted before a reload and forward each, once, to the old answer of a name. The owner accepted this. A reload counts as applied when a worker of the nginx master appears that was not there just before the signal; a worker the master starts again for another reason within those 10 seconds would count too, and the command is the name `nginx` found through the pinned image's `PATH`. The owner accepted this on 2026-11-15 (w12i). A pending exec stops holding back reloads 2 minutes after it was recorded, so one the Engine still runs after that can overlap a later reload.
- A custom location whose static name stops answering makes nginx's configuration test fail. NPM then answers every later proxy-host update with an error, every join of NPM is refused at its first reload, and every upgrade refuses, because nginx does not start after a restart of NPM's container (inferred from how nginx loads its configuration, not read from the pinned image). The upgrade and its undo refuse up front with `npm.forward_unanswered`, naming the location and its forward host, and leave NPM running. An `operate` caller can still stop or disconnect the container such a name answers to, or a DNS name can stop answering, after the upgrade's check after the pull, which runs right before NPM is stopped: the recreated container's nginx and then the original's, restored by the rollback with the same configuration, cannot load it, and every proxied site, the panel exposure included, stays down until the name answers again. The undo of a finished upgrade has the same window after its check, with no rollback after it, and an undo retried after a cut-off one does not repeat the up-front refusal. The owner accepted this on 2026-11-15 (w12i).
- An attach on a network NPM is already on with no claim (joined by hand, or left by the detach of a preexisting claim) runs the held-address check and a reload, and disconnects NPM when either fails or a check could not be made (an inspection or a listing that failed), as after a fresh join, except on `darkpanel-npm`, which NPM never leaves, where it refuses without a disconnect; so an `operate` caller who makes `nginx -t` fail can take NPM off such a network. That disconnect is not journaled, and the refusal is Definite although the host changed. The owner accepted this on 2026-11-15 (w12i). An attach whose connect the Engine refuses and that then finds NPM on the network takes that join as one already there and handles it this way, its claim marked preexisting and held to the static address it asked for; the undo of a detach in the same case leaves a network with a claim as it is and otherwise checks it this way.
- Port 81 is published on 127.0.0.1 before Darkpanel creates NPM's first administrator, so a local user who reaches it during a deploy can create that administrator first. If NPM then answers Darkpanel's creation with 400, the deploy fails and leaves the instance running, and until the operator undoes the change the other user holds the administrator.
- Let's Encrypt's duplicate-certificate limit can refuse a repeated add.
- The reload no longer updates a proxy host. The harness step `reload-follows-name` runs the attach and the exec reload against the pinned image on the four harness systems, on the branch before the merge (gate 7). A disconnect of NPM from `darkpanel-npm` on the pinned Engine was not run, because the host where this work was done forbids using its Docker daemon. A reading of the pinned image's source, and tests against the test Engine and a fake NPM, stand in for it.
- An `operate` caller can stop the container holding a forwarded address during an upgrade, after its check after the pull. The new container can then take that address at its start, until the verification after the start takes it off that network.
- A forward host holding an nginx variable is resolved by nginx per request and is not counted.
- Darkpanel drops an operator's advanced-configuration line that sets X-Darkpanel-Client only when it holds that directive alone; a kept line that still sets it makes nginx send the header twice, which fails closed on panel hosts.
- An upgrade cannot repair an NPM whose API does not answer; the refusal tells the operator to start NPM and retry, or to remove and redeploy the instance. A finished upgrade cannot be undone while the upgraded container is in place and NPM's API does not answer either.

### DERP host

#### Threats

- A tampered derper binary, and a downgrade to an older artifact.
- A derper that relays for strangers.
- A version mismatch that makes client verification fail open or closed wrongly.
- A service account that Darkpanel did not create being removed.
- The probe used against internal targets.
- A compromised `darkpanel-derp` account that redirects or blocks a read the agent makes as root.

#### Mitigations

- Derper is built by the release workflow from upstream at a pinned version with a pinned module environment, and is listed in a manifest of per-architecture SHA-256 digests that is verified through the release's signature. The manifest parser refuses duplicate members (`internal/modules/derp/artifact`, `release/releasetool`).
- The agent installs derper as a systemd service under the system user `darkpanel-derp` with `NoNewPrivileges=yes` and only `CAP_NET_BIND_SERVICE`. It records that it created the user only after `useradd` succeeded, so uninstall never removes an account somebody else made (`internal/modules/derp`).
- Derper runs with `-verify-clients` unless the install input sets `verifyClients: false`, a supported opt-out whose plan warns that any node that knows the region can relay through the server. With the flag, derper checks every client's node key against the host's own `tailscaled` and refuses the client when `tailscaled` fails (`internal/modules/derp`).
- The host's `tailscaled` is pinned and held at the derper version, and a pin that fails rolls the package back, and so does a failed step that writes the repository file, on a context of its own, even when the forward step's context has been cancelled (`internal/modules/tailscale`, `internal/modules/tailscale/package_pin.go`).
- Derper's node key file lives in `/var/lib/darkpanel/derp`, a directory owned by `darkpanel-derp`. Darkpanel creates it at mode 0700 and gives it to the service user at that mode; a directory the service user already owns is accepted as it is, without a mode check (`internal/modules/derp/server/server.go`, `internal/platform/files_servicedir.go`). Darkpanel does not set the mode of the key file itself, which derper writes.
- The agent reads DERP certificate and key files through the platform's descriptor-based reads: no symlink beneath the service directory, a regular file only, and at most 1 MiB, so a compromised `darkpanel-derp` account cannot redirect a root read or block the agent with a FIFO or a huge file (`internal/platform`, `internal/modules/derp`).
- Certificate reads refuse symbolic links only beneath the service directory that holds the certificates, so a link the host owner placed at or above that directory keeps working for reads (`internal/modules/derp/deps.go`). Installing the DERP server and renewing its certificate still refuse such a link, because they open the parent of the service directory with no symbolic link allowed at any level: a host with `/var/lib` linked to another disk can read its certificates but cannot install or renew them (`internal/platform/files.go`, `internal/platform/files_servicedir.go`).
- `derp.node.probe` needs the `operate` scope. The probe uses a throwaway node key (`internal/platform/tslocal/derp.go`). It accepts only an IP literal or a lower-case DNS name of at least two labels made of letters, digits and hyphens, and refuses loopback, unspecified, multicast, link-local, RFC 1918, CGNAT (`100.64.0.0/10`) and ULA (`fc00::/7`) addresses, as literals and among the addresses a name resolves to, after it unmaps IPv4-mapped IPv6 addresses (`internal/netguard/netguard.go`). A failed probe reports one value of a fixed set (`timeout`, `connection_refused`, `unreachable`, `tls_handshake_failed`, `certificate_not_trusted`, `pin_mismatch`, `bad_answer`, `no_stun_answer`, `failed`), and the raw error appears only in the agent's debug log (`internal/modules/derp/node_probe.go`).
- The probe refuses the special-purpose forms that reach internal networks, among them `64:ff9b::/96`, `0.0.0.0/8`, `240.0.0.0/4` and `198.18.0.0/15` (`internal/netguard/netguard.go`).

#### Residual risk

- Holding `tailscaled` at derper's version delays its security updates on that host.
- A failed probe reports only a fixed error value, so finding the cause of a failure needs the agent's debug log.
- Documentation ranges stay allowed as probe targets and there is no allowlist. Only a caller with the `operate` scope can choose the target.
- Derper itself answers unauthenticated STUN and HTTPS probes from the internet.

### Package management

The `system` module runs apt and dpkg as root on agent hosts, schedules reboots and installs, updates and uninstalls Docker Engine from Docker's repository.

#### Threats

- Name injection: a package name read by apt as an option, a version or release, an install or remove suffix (`foo-`, `foo+`) or a regular expression.
- Removal of a protected package by a change whose dependencies pull it out: the SSH server, the network stack, the bootloader, the running kernel, the firewall or Docker itself.
- A change applied against a host that moved since its plan, removing packages the plan did not show.
- A hostile or failed package source, including Docker's repository, or a second Docker source that overrides it.
- Docker data loss: a purge that follows a symlink, crosses onto another mount, deletes a custom `data-root`, or runs while Darkpanel-managed containers still exist.
- A Docker uninstall that leaves the firewall's Docker integration on, or that a pending firewall revert turns back on, for a host without Docker.
- A reboot or a removal of Docker while another change or a backup run has not ended, which cuts it off or reverts it.

#### Mitigations

- Names reach apt only as vector elements after `--`, only after a pattern that refuses a leading `-` and any `:`, `=` or `/`, and only when exact: an entry of `apt-cache pkgnames` to install, an installed package to remove, purge or upgrade. The exec rules accept only the vectors the module builds, with a fixed environment that suppresses prompts and needrestart's service restarts (`internal/platform/exec_rules_system.go`, `internal/modules/system/names.go`).
- Every package change simulates first and refuses a simulation that removes a protected package, naming it and why; only the Docker uninstall and the undo of the Docker Engine install may remove the five Docker packages. The task simulates again and refuses with `system.plan_stale` when the set differs from the confirmed plan (`internal/modules/system/protected.go`, `internal/modules/system/planset.go`).
- Every change is a planned, audited action; irreversible ones need the typed host name, a purging uninstall `purge docker on <host>` (`internal/modules/system`).
- Docker's keyring is embedded and pinned by fingerprint, another `download.docker.com` entry refuses the install, Docker's list is refreshed alone and any fetch or signature failure refuses it, and the uninstall removes only the files the ownership store records as Darkpanel's (`internal/modules/system/docker_repo.go`, `internal/modules/system/act_docker_uninstall.go`).
- The purge deletes only `/var/lib/docker` and `/var/lib/containerd`, through directory descriptors, never following a symlink or crossing a mount, and the plan runs the same checks; a custom `data-root` is named and left alone; the purge is refused when the daemon cannot list containers and volumes (`internal/platform/purge.go`).
- The Docker uninstall refuses while the firewall's Docker integration is on, while a change on the host has not ended or a backup run holds a lock, and while a container belongs to a Darkpanel module: by its label, or, for a Git stack, whose files write the labels, by the folder of its Compose project (`internal/modules/system/act_docker_uninstall.go`, `internal/modules/docker/owned.go`).
- A reboot goes through logind's `ScheduleShutdown` 15 seconds ahead, honours inhibitor locks and is refused while another change on the host is being applied or undone, goes on after a restart of the agent or awaits its confirmation, and while a backup run holds a lock. The engine's locks say so (`internal/platform/reboot.go`, `internal/modules/system/act_reboot.go`, `internal/core/lifecycle/reserve.go`).

#### Residual risk

- Installing or upgrading a package runs its maintainer scripts as root; this is the operator's confirmed choice and equivalent in power to the Docker and Compose actions.
- A package source the host already trusts is trusted as apt trusts it.
- An uninstall without purge proceeds when the Docker daemon does not answer, and its plan says the labelled-container check could not run.

### Host administration

The `services`, `users`, `fail2ban`, `console`, `jobs` and `tuning` modules manage what the operator owns on a host. ADR 0020 records each place where they step outside the declared paths and allowlisted commands of ADR 0009, with its bound.

#### Threats

- A stolen session or API token used to open a root terminal, read secrets from files, or plant a job that runs as root.
- A cross-site page in an admin's browser opening a terminal WebSocket with the admin's cookie.
- A compromised controller turning the console or jobs on and using them: step-up and enablement are both judged by the controller.
- An SSH change, a lock, a key removal or a password removal that leaves no account able to sign in.
- A file manager write that follows a symlink planted by an unprivileged user, or that changes Darkpanel's own state.
- A unit change that powers the host off, cuts the agent's network, or fights another module's change.
- A password kept in a plan row, a log or an answer after it was set.
- A terminal or transfer that outlives the access that opened it.

#### Mitigations

- The console and jobs are off by default per host and need admin on the host. A terminal open needs a fresh TOTP code traded for a single-use ticket valid 30 seconds and bound to the session and host; file content reads, file writes, job create and update and the account actions that grant a way in need step-up, a session elevated by a code within 15 minutes. A code is accepted once, wrong codes count against the sign-in rate limit, and API tokens cannot step up (`internal/controller/auth/stepup.go`, `internal/controller/api/channels.go`).
- The terminal WebSocket requires an `Origin` equal to the panel's own origin as well as the ticket, and channels and transfers are rechecked with the event streams: sign-out, user disable, demotion, revocation and module disable end them with `revoked` or `expired` (`internal/controller/api/channels.go`, `internal/controller/api/files.go`).
- The host-local policy file `/etc/darkpanel/agent-policy.json`, written only by root on the host through `darkpanel agent policy deny|allow`, denies the console and jobs whatever the controller pushes; the agent's shell, file provider and job timers check it beside the module flag (`internal/agent/runtime`, `internal/cli/agent_policy.go`).
- The shell starts only through `platform.Shell`, in its own transient scope, and only for the console module; the file manager resolves every target with `openat2(RESOLVE_NO_SYMLINKS)` and refuses writes under `/proc`, `/sys`, `/dev`, `/run`, `/boot/efi`, `/etc/darkpanel`, `/var/lib/darkpanel` and the Darkpanel binary, and reads under `/proc`, `/sys`, `/dev`, `/etc/darkpanel` and `/var/lib/darkpanel` (`internal/platform/shell.go`, `internal/platform/consolefiles.go`, `internal/modules/console`).
- The agent journals every terminal open and close and an intent and a result for every file change, so the controller's audit receives them at least once and an agent crash leaves an `error` result with the error `interrupted` rather than no record; no terminal content is stored (`internal/modules/console`, `internal/controller/audit`).
- The guard `users.no_way_in` refuses a change after which no account could sign in, judged on the settings sshd itself prints (`sshd -T`, or `sshd -G` where that fails); sshd changes revert unless confirmed, and `authorized_keys` is written only inside a home and `.ssh` that pass sshd's StrictModes rule (`internal/modules/users`, `internal/platform/homefiles.go`).
- Passwords are secret inputs fed to `chpasswd` on standard input, never logged or returned, and erased from the sealed plan row on agent and controller when the change ends or the plan expires (`internal/modules/users`, `internal/core/lifecycle`).
- `services` refuses power, isolate and final-target units, Darkpanel's own units and D-Bus, guards the network stack and the tailnet link without override, and needs admin, the unit name typed and an idle managing module for units another module manages (`internal/modules/services/rules.go`).
- Jobs run only as units of the recorded `unit-set` pattern, never through the shell provider, and only as root or a login user (`internal/modules/jobs`, `internal/platform/files_unitset.go`).

#### Residual risk

- An admin with the console holds root on that host by design; the bound is who is admin, the step-up and the audit, not what the shell can do.
- A compromised controller holds root on every host where the console or jobs module is on, and on every host where the `users` module is on, which can add a key to root or a member to `sudo`. The host-local policy file denies the console and jobs, the two ways to run any command, where the owner set it; it does not bound the `users` module.
- A command typed into the terminal is not recorded, only that a terminal was open, for how long and how many bytes passed.
- The lockout guard cannot see the overrides of an sshd `Match` block, and says so.
- A job's command can hold secrets that admins on the controller can read.

### Data services

The `backups`, `databases` and `stacks` modules and the docker module's image update checks keep the fleet's data and deploy configuration written outside Darkpanel. ADR 0021 records their additions to ADR 0009. The docker module also keeps each host's sign-ins to container registries, which ADR 0023 records.

#### Threats

- A stolen repository password or destination credential used to read every backup of a host.
- One host's destination credential used to delete or encrypt the repositories of the other hosts at the same destination.
- A writer of a stack's repository asking for a privileged container, a host namespace or a bind of the host's root, or naming a program that Compose itself runs on the host, to take root on the host.
- A writer of a stack's repository naming a file outside the checkout, such as another stack's `.env`, to read it in a container, or planting a link in the stack's data directory for a later service to mount.
- A Compose file written so that the check reads one thing in it and Compose another.
- A writer of a stack's repository passing a container off as one of a Darkpanel module, which nobody may then stop or remove.
- A repository, or the server it is on, that makes the agent, git or Compose work without end or take all the memory of the host.
- An automatic deploy or update running a bad commit or image at night, with no one watching.
- A secret (env value, token, deploy key, database password) leaking into a plan, a read, an error, the journal, the audit or a log.
- A member, or whoever holds a read token, learning from a change or the audit log where the backups are.
- A compromised host putting a command of its own into the recovery kit, which an admin pastes into a root shell on another machine.
- A database dump that was cut short restored over good data, or the owner of one database using a restore to act as the instance's superuser.
- A registry password leaking into a plan, a read, an error, a log or a message, or its user name shown to a member.
- A writer of a stack's repository reading the file that holds the passwords of the host's sign-ins, or running private images that were meant for others.
- A hostile registry, or a name that looks like a well-known one, collecting the password that is typed for it, or repeating it in an answer that Darkpanel shows or logs.
- A sign-in that no longer works locking the account out, or keeping the host from public images and their updates.

#### Mitigations

- The controller generates each repository's password, holds it sealed and shows it once as the recovery kit; showing it again needs a step-up. Destination credentials are sealed on the controller and on each host and never shown again (`internal/modules/backups/controller/repo_init.go`).
- The controller keeps a repository's password after its host is lost or forgot the repository, and deletes it only with its destination. That is refused until each host has said that it forgot its repository: one that was rebuilt or put back to an older image lacks it too, and needs the password. Only an admin can give up a host that cannot say so, by its name, and the plan names the hosts whose passwords go (`internal/modules/backups/controller/held.go`).
- A destination's credentials go only to hosts a fleet admin picked: to test the destination, to set up a repository there, or by giving the controller the password of one. A setup or an adoption lasts until the repository is given up. The controller records by itself that a host was asked to forget its repository, that a setup was undone and that an update of the destination withheld the credentials, so no host is sent another key by keeping silent about it, by refusing once the key was changed, by calling the forget failed, through a setup that was running then, or by having the repository again. A test of the destination, which gives the host the credentials too, is refused from such a host. A host that says on its own that it has a repository there is shown at the destination and sent nothing. The plan of an update names the hosts that are not sent the new credentials and those that are once a setup that can still complete does, and an update is refused when that changed since (`internal/modules/backups/controller/credentials.go`, `internal/modules/backups/controller/destinations.go`, `internal/modules/backups/controller/held.go`).
- A controller restored from a backup sends no host a destination's credentials until an admin updates the destination, whose plan names the hosts, or sets one up again (`internal/modules/backups/controller/held.go`).
- The controller makes the restore command of a recovery kit and what stands beside it. Of a kit a host reveals it passes on the password, the restic version and the repository's name, after a check that they can be nothing else. A kit that is not the one the controller has on record says that only the host vouches for it, and only one of a repository whose setup stands names the destination's settings of now (`internal/modules/backups/controller/target.go`).
- A host that never ends its part of a setup holds up no other host once an admin releases the change, also after the host was revoked. The part of a host that was deleted counts as ended (`internal/core/lifecycle/composite_ops.go`, `internal/controller/dispatch/children.go`).
- What the steps of a setup are given, the repository's password and the destination's secret, is deleted from the controller's database within ten minutes of its end (`internal/core/lifecycle/recover.go`).
- Secrets travel only in secret input fields, which every journal, audit row and log records redacted, and only in a process's environment, never on an argument vector (`internal/core/schema/redact.go`).
- What a database engine says when it refuses a statement can quote the data in it. The databases module's reads, a change's error and a backup run's record show those words to admins of the host only; everyone else reads that the engine refused (`internal/modules/databases/reads.go`, `internal/controller/api/scope.go`, `internal/modules/backups/run.go`). A dump that does not load names the engine's errors up to what they quote (`internal/modules/backups/restore_db.go`, `internal/modules/backups/loaderrors.go`), and leaves neither its statements nor its rows in the server's log, which everybody who may read the host can read (`internal/modules/databases/pgload.go`).
- What a program of the host says when it refuses something can quote its files, its command line or a script's output. The words of systemd, apt, dpkg, logind, fail2ban, sshd, swapon and Docker have codes of their own, whose detail only admins of the host read (`AdminDetail` in `internal/core/errcode/errcode.go`); a known cause has a text of Darkpanel's under another code. restic's words stay in the causes that everybody who reads the host sees, without the secrets and without what tells where the repository is (`internal/modules/backups/restic.go`).
- No read returns the environment values of a stack's or a database instance's containers. `docker.container.reveal-env`, which shows an admin those of other containers, refuses them (`internal/modules/docker/owned.go`).
- The detail of an error whose code has `AdminDetail` leaves the controller to admins of the host alone; everybody else reads the code's title. That holds for a refused read or plan, a change and its steps, a rollout and the end of a stream (`internal/core/errcode/errcode.go`, `internal/controller/api/wire.go`, `internal/controller/api/scope.go`, `internal/controller/rollout/actions.go`). The controller does not log the words. The agent does, and the journal of Darkpanel's own units is for admins of the host (`internal/modules/services/journal.go`).
- To see that a config or secret given by its value changed, the agent keeps an HMAC-SHA256 of the values of each stack service, under a key derived from the agent's role key. No read returns it (`internal/modules/stacks/given.go`).
- Where a destination or repository is, and its key id, is shown to admins only. Below admin a repository's read leaves the location out, and the output, the effects' states and the audited input of every action that names one read `[redacted]` (`internal/modules/backups/repo.go`, `internal/controller/api/scope.go`, `internal/controller/coreactions/audit.go`).
- An untrusted stack's configuration is checked, raw and as Compose resolves it, before a deploy, update, undo or delete has Compose start or remove anything; `stacks.restricted` refuses privileged containers, host namespaces, added capabilities, devices and binds outside the stack's directory. Trusting a stack needs a step-up, and the web UI shows it as "Trusted with root" (`internal/modules/stacks/policy.go`).
- `docker compose up` and `docker compose down` both run the program that a service names as its `provider`, on the host and as root. Before each of them on an untrusted stack the check reads what is checked out then, and the stack's lock keeps git from changing it until the command has ended. When the check refuses the files, nothing is started, and a delete or the undo of a first deploy removes the containers through the Docker API, which reads no file. The other Compose commands Darkpanel runs on a stack, `config` and `pull`, start no such program (`internal/modules/stacks/deploy.go`, `internal/modules/stacks/secrets.go`).
- Every file that an untrusted stack's Compose files name, such as an `env_file`, an `include` or the file of a secret, has to lie in the checkout. The check looks for it in the directory Compose reads it from, and refuses a path that starts with `~`, holds a variable or reaches the checkout through a link outside it, which a container could change after the check (`internal/modules/stacks/policy.go`).
- Compose has a YAML reader of its own, and two readers can take one text for two things. So Compose never gets a Compose file of an untrusted stack as it was committed, not for a plan either: the check first writes each one back as it read it, in a form that leaves nothing to interpret and names every file by the absolute path that was checked. A tag that is not YAML's own is refused, because Compose gives `!reset` and `!override` a meaning (`internal/modules/stacks/yaml.go`, `internal/modules/stacks/deploy.go`).
- A few lines can ask for hours or gigabytes in more ways than a check can foresee, so every plan has a time limit, and so has every `docker compose config` together with the check of the files before it. `config` and git, which read what is in a repository or on its server, have a memory limit that the kernel holds them to. The check of an untrusted stack refuses includes that lead back to themselves, and bounds the number, the size and the nesting of the Compose files. A refusal is the plan's answer, so an automatic deploy is not tried again at that commit; one that was cut short, which a busy host can cause too, is planned once more after the next fetch (`internal/modules/stacks/limits.go`, `internal/platform/exec.go`).
- Darkpanel knows the containers, networks and volumes of its modules by the label `darkpanel.module` and refuses others a change to them. The check of an untrusted stack writes that label empty into the files Compose gets, and into every service, because Docker gives a container the labels of its image that it does not have itself (`internal/modules/stacks/policy.go`).
- Automatic changes run through plan and apply as `system:auto-deploy` or `system:auto-update`, appear in the audit under those actors, roll back on failure and notify (`internal/modules/stacks/controller/service.go`, `internal/modules/docker/controller/service.go`).
- A database dump is restored over existing data only when this host recorded that it finished. One the host has no record of, such as one from before it was rebuilt or put back to an older image, is offered as unconfirmed and restored only as a copy or into a new database. What a dump that was cut short left is not offered: a run records each dump before it starts, and the next run forgets the ones that did not end (`internal/modules/backups/snapshots.go`, `internal/modules/backups/retention.go`, `internal/modules/backups/restore_db.go`).
- A backup run removes only snapshots that its own plan stored under this host's id of the same sources, so a plan of another host at the repository, or a later plan of the same name, costs nobody a backup (`internal/modules/backups/retention.go`). The snapshot list marks those of another host, and the plan of a restore in place names the host id (`internal/modules/backups/snapshots.go`, `internal/modules/backups/restore_inplace.go`).
- A dump of a PostgreSQL database is loaded with the rights of the users whose data it is. Each restore makes a temporary user that is a member of exactly these users. It has no password and has expired, so nobody signs in as it over the network, and it is removed after the load, or by the next restore when that fails. Its session never had other rights, so what an ordinary user planted in a database, or somebody wrote into a forged archive, cannot get any back. The plan names the users. One who could open the database, or create in it, and owns nothing there is none of them, because its owner lets in whom he likes (`internal/modules/databases/pglist.go`, `internal/modules/databases/pgload.go`, `internal/modules/backups/restore_pgload.go`).
- PostgreSQL runs the function of an index with the rights of the table's owner, also when it analyzes the table by itself. So a restore makes nobody the owner of a table whose rights go beyond the databases, unless it runs with superuser rights and the dump names him: a table that such a user owns now goes to its owner in the dump, and what the temporary user made goes to one of the users who loaded, or stays with it (`internal/modules/databases/tablerights.go`, `internal/modules/databases/pgload.go`).
- A dump that needs the superuser is refused from its own list before anything is changed. Only an admin who sets that input, with a fresh code and the backup plan's name typed, has it loaded as the superuser. The plan and the dialog say what this allows and whom one has to trust then, because an owner can bring the refusal about. When a user gained rights over the whole instance during such a load, the change fails and names that user (`internal/modules/databases/pglist.go`, `internal/modules/backups/restore_pg.go`, `internal/modules/backups/restore_pgload.go`).
- Over a database that exists a PostgreSQL dump is loaded in one transaction: all of it, or nothing. A load that lost its client or its task is ended in the instance, which then says what became of the transaction (`internal/modules/backups/restore_pgload.go`, `internal/modules/backups/restore_recover.go`).
- The owner of a PostgreSQL database can change the settings of every session in it, such as the path on which the names of functions are looked up. Every program that Darkpanel runs in an instance therefore sets its own, which win over those (`internal/modules/databases/pgload.go`, `internal/modules/databases/sql.go`).
- A restore of PostgreSQL's users and grants sets the superuser's password back through a SCRAM-SHA-256 verifier, so the password cannot reach the container's log (`internal/modules/databases/sql.go`).
- Signing a host in to a registry, and the undo of it, need an admin and a step-up, so no API token can do either. An admin's token can list the sign-ins and remove one, but no read returns a password, and a plan does not say whether the password typed is the stored one, so nobody can test guesses with it. Below admin the list is refused, and the output, the effects' states and the audited input of these changes read `[redacted]` (`internal/modules/docker/registry_login.go`, `internal/controller/api/scope.go`).
- A registry password rests sealed in the agent's database: with its sign-in, in a plan until the plan's change ended or the plan has expired, and, once it was replaced, with the change that did so until that can no longer be undone. It is in no argument and no environment variable. Compose takes it from a file alone, so the sign-ins in use also stand in `/var/lib/darkpanel/agent/docker-config/config.json`, mode 0600 and owned by root. That file is written from the sealed rows inside the database's write lock, so no run brings back an entry that a sign-out has just removed (`internal/modules/docker/registryauth`). Neither the file manager nor a backup plan takes a path in `/var/lib/darkpanel` (`internal/platform/consolefiles.go`, `internal/modules/backups/plan.go`).
- The check of an untrusted stack refuses `use_api_socket`, which would copy the sign-ins into the container, every bind outside the stack's directories, and every path that starts with `~` or leads out of the checkout. Behind the check, Compose has no home directory, so that `~` leads nowhere near the file (`internal/modules/stacks/policy.go`, `internal/platform/exec_rules.go`).
- A sign-in is sent only to the registry that it is stored for, by Docker's own rules for an image's name: `ghcr.io.evil.example` is another registry, for which nothing is stored. The form says where the password goes, asks about a name that looks like that of a well-known registry, and is never filled in by an address, so no link from elsewhere can ask an admin for a password. Opened from an image, it says who chose the image, and fills its registry in only when that is well known or the host is signed in to it (`internal/modules/docker/registryauth/reference.go`, `web/src/modules/docker/registry-name.ts`, `web/src/modules/docker/registries.ts`).
- An error that a registry answers is cut at 64 KiB, matched against fixed patterns and never shown. Only one that no pattern knows is logged, on the host, without addresses, cut to 200 characters, and without the user and the password in any form in which they are sent or repeated (`internal/platform/dockerapi/registry.go`, `internal/modules/docker/registryauth/answer.go`).
- A sign-in that its registry refuses leaves the file, and public images are pulled without it. The registry is asked about it again at most once in 15 minutes, and by the daily check once in 23 hours. The four large registries, which count wrong passwords, are never asked about a made-up user (`internal/modules/docker/registryauth/ask.go`, `internal/modules/docker/registryauth/reference.go`). One message says that a sign-in is refused. What a host reports as refused has to have the form of a registry's name and counts against the 200 messages a day about that host's images (`internal/modules/docker/controller/service.go`).
- A sign-out deletes the password from the file and the row and ends the undo that could bring a replaced one back. Removing Docker through Darkpanel does the same with every sign-in, and its plan names the registries and no user (`internal/modules/docker/registryauth/file.go`, `internal/core/lifecycle/locks.go`, `internal/modules/system/act_docker_uninstall.go`).

#### Residual risk

- A destination credential is shared by every host that uses the destination, so one compromised host can delete other hosts' repositories. Turn on the storage provider's object lock or versioning with a retention period, or give each host its own destination.
- Whoever controls an enrolled host can claim a repository at a destination whose id they know, and every admin of a host is shown the ids. The destination then shows the host, and a delete of it asks for the host by name; no other change waits for it. A fleet admin who sets up a repository on that host, tests a destination from it, or gives the controller a password for it, gives the host the destination's credentials. Do that only for a host you know to back up there.
- A host that an admin set up is sent the destination's new credentials until its repository is forgotten there, an update withholds them from it, or the host is revoked. Do one of these when you change the credentials because of a host you no longer trust. A backup of the controller brings back a setup that ended after it was taken: the plan of the first update after a restore names such a host, and only the admin knows that it is not to have the credentials.
- Whoever can write to a trusted stack's repository holds root on the host.
- Anyone holding a recovery kit can read the backups it names. An admin can give a second host the kit of the first: whoever controls either host can then read and delete the backups of both. The plan of the change that takes the password names the hosts that have the repository already.
- Deleting a destination, or the record of a host that is gone, gives up the controller's copy of the repository passwords. Whoever lost the recovery kit as well cannot open those backups again. So does an uninstall of the controller's host; its plan names the hosts whose passwords go.
- Code in a PostgreSQL database runs with the rights of whoever uses it. An admin who signs in as the superuser and reads the view of an ordinary owner, or writes to such an owner's table, runs that owner's code as the superuser. This needs no restore.
- The owners of one PostgreSQL database can act as each other. While a dump loads, its code can use the rights of every user the plan names, create in their schemas and set another's password. They can do so without a restore too, by a function in a schema that the others use. Give users who do not trust each other separate instances.
- A dump that is loaded with superuser rights can take over the instance and run programs in its container, and an owner of the database can bring about the refusal that leads an admin there. Darkpanel finds a user who became a superuser meanwhile, and not one who hid better.
- The owner of a PostgreSQL database can make its backups fail, by closing it to connections. The run says so.
- Whoever can write to a repository and knows its password can forge an archive that names any ordinary users of the instance, act as them while it loads, and end the load's transaction early. The plan names these users, and the pre-restore dump holds what was there before.
- The dumps of MySQL and the users and grants of an instance are loaded as the superuser. No way is known in which the owner of a MySQL database has a restore run code with more rights than its own.
- A fault in `pg_restore`, or in the script of an extension that PostgreSQL trusts, can be used from a dump, inside the instance's container. A load can burn time for 24 hours, and disk until 512 MiB are left.
- Whoever can write a stack or Compose file for a host, an untrusted Git stack included, can run every image that the host's sign-ins can read, copy its content out and use up the account's pull limit. No sign-in is limited to one stack. The form, the plan and the user page say who can run what, and the form and the page advise an account that reads only what the host needs.
- Root on a host reads the passwords of that host's sign-ins, and so does a container of an admin's own Compose project that mounts their file or sets `use_api_socket`; whoever writes such a project is root on the host already. No other host's sign-ins are there, so give each host a token of its own that only reads.
- Up to five copies of the agent's database, taken before its last updates, keep the password of a removed sign-in, sealed, on the host that also has the key to open it. `uninstall --keep-data` keeps all of this and the file. Only revoking the token at its registry ends its use.
- A registry gets the password that is typed for it, a hostile one or one with a mistyped name too, because it has to be asked. Docker also sends a sign-in to Docker Hub on to a mirror that root named in `daemon.json` and that asks for one, and without encryption to a registry that root named there as insecure. The writer of a stack can name an image at a registry of their own, which then asks for a sign-in: the form says who chose the image and leaves the registry to the admin, who can still type it. A compromised controller sees the passwords that are typed while it is compromised; it stores none.
- The first Compose run after a token expired sends it once for each image, as Docker itself does. In a project with many images that can lock the account out for some minutes, before Darkpanel sets the sign-in aside.
- Whether a registry refused a sign-in is read from Docker's words, which differ by release and by registry. An answer that is read wrong can set a good sign-in aside until it is asked about again, or leave an expired one in use.
- An operator can pull any image that the host's sign-ins can read, though only an admin can run it there, and can remove the sign-ins by uninstalling Docker.
- The plan of a sign-in has Docker connect to the host and port that an admin names, and tells what kind of answer came. Only an admin can do this, after a step-up, and an admin can run containers on that host anyway.

### Monitoring

The `monitors` module lets a host of the fleet, the place of a monitor, ask websites, ports, certificates and machines every minute, from an agent that is root and at addresses that an admin named. ADR 0022 records its decisions.

#### Threats

- A member reading the monitors, figures or alerts of a host outside their grants, the name of such a host as the place of a monitor, or a token in an address.
- An operator pointing a check at an inner address, or using **Check now** to flood a target or to hold up the checks of others.
- Whoever holds an API token searching the network of a host, or reading an inner page letter by letter with the expected text, without a trace.
- A check reaching the metadata service of a cloud, which hands out the credentials of the server, or a service that only the place reaches, through an address, a name or a redirect.
- A compromised place inventing results, flooding the notification channels or slowing the controller with its answers.
- A hostile or broken target exhausting the agent or ending it, with an answer that never ends, is huge or cannot be parsed.
- The server that a redirect leads to reading the address before it, with its token.
- Somebody between the place and the target answering for the target.
- Whoever reads a notification channel, or runs its service, learning addresses inside the network.

#### Mitigations

- The reads drop what belongs to a host outside the caller's grants, or answer `not_found` for it, and show a monitor of no host only to who may read the whole fleet. Every number counts what the caller may see. Below admin an address is cut to its host and port, the expected text is left out, and the place is named only to those who may read that host. A test reads each of them as a member (`internal/modules/monitors/controller/reads.go`, `internal/controller/api/leak_test.go`). What a change records reads `[redacted]` below admin (`internal/controller/api/scope.go`, `internal/controller/coreactions/audit.go`).
- Only an admin names a target. **Check now** takes a monitor as it is defined and needs `operate` on the host it belongs to. It repeats no check that began less than 5 seconds ago, and has one batch at a place, beside the three of the schedule (`internal/modules/monitors/controller/checknow.go`, `internal/modules/monitors/controller/schedule.go`).
- The read that carries the checks of the schedule has no route, no command and no page, so no token reaches it (`internal/core/contract.go`, `internal/controller/api/actions.go`). A test and every change need an admin and leave an audit entry with the caller and the targets. That of a test names hosts and ports only (`internal/modules/monitors/monitors.go`).
- No check goes to a link-local, multicast, reserved or metadata address. After a redirect from a public address none goes to a private one, to the place itself or into a network of the place that the redirect did not come from. The rule judges the address that is dialled, after the lookup, and an IPv4 address written as an IPv6 one as what it is (`internal/netguard/netguard.go`, `internal/modules/monitors/check/connect.go`).
- The controller takes only results it asked for, with reasons it knows, numbers in range and an address that fits its network (`internal/modules/monitors/controller/answer.go`, `internal/modules/monitors/check/check.go`). A batch has 50 seconds. The alerts of a place send 60 messages an hour and after that one every 10 minutes, and a single alert sends 10 an hour (`internal/modules/monitors/controller/service.go`, `internal/modules/monitors/controller/limits.go`).
- Of the proxy hosts that a host claims to have 800 names are looked at. One list of suggestions holds 300 names, in which the hosts take turns, and says which of them know more (`internal/modules/monitors/controller/suggest.go`).
- An answer is bounded by the timeout of the check, 64 KiB of headers, 1 MiB of text that is read 4 KiB at a time and not kept, and 5 redirects. What a target sends is read on goroutines that recover, so a panic fails one check and does not end the agent. Kept of it are only the status, the times, the host a redirect led to and, of the certificate, its dates, its faults and its issuer in printable characters (`internal/modules/monitors/check/website.go`, `internal/modules/monitors/check/certificate.go`). A host has 64 checks open at most (`internal/modules/monitors/check/check.go`).
- Every redirect gets a new connection, and no header of the request names the address before it (`internal/modules/monitors/check/website.go`).
- The certificate is judged before the request is sent, so a server that cannot be verified never sees the path or a token. Only an admin lets a monitor accept a certificate that is not valid (`internal/modules/monitors/check/website.go`).
- A message names the monitor or the host it is about and says what is wrong, but no address, no expected text and no other host that checks. A test goes through every alert, scope and reason (`internal/modules/monitors/controller/texts.go`, `internal/modules/monitors/controller/texts_test.go`).

#### Residual risk

- An address with a token lies in clear text in `controller.db`, which only the controller's user can read, and is shown to admins. Each change keeps it in the change record and the audit log, which nothing deletes, also after the monitor is gone. The user guide advises an address without one.
- An admin, or whoever holds an admin's API token, can search the networks of the hosts with monitors and tests, though not without a trace.
- Whoever owns a monitored name can lead it to an inner address of the place. A plain `http` check then sends that server a `GET` with the path that the admin chose. No answer reaches the owner of the name.
- A compromised place can hide an outage of what only it checks, or report one that is none.
- A place that reaches no second target in the same way cannot tell its own lost connection from a dead target. The message says so.
- Every target sees the address of the place.
- Where a monitor accepts a certificate that is not valid, anybody between the place and the target can answer for the target.
- A compromised host can put names of its choice into the list of suggested websites, as proxy hosts it claims to have. Nothing is checked until an admin adds it.

### Security check

The `baseline` module reads every host once a day as root, judges on the controller what it read, and shows what an attacker could use. ADR 0022 records its decisions.

#### Threats

- A member reading the weaknesses of a host outside their grants, or learning from an answer that the host exists.
- A viewer reading a secret, a command for a root shell or the path of a unit's program through a finding, or keeping a host busy with checks.
- An operator, or whoever holds an API token, accepting a finding to hide it.
- Whoever reads the notification channel, or runs its service, learning what is open on which host.
- A compromised host attacking the controller, its database or an admin with its answer: megabytes of invented findings with other names each day, or a file name that turns the command an admin copies into another one.
- An unprivileged local user of a host making the agent follow a link, wait on a pipe or a dead mount, read a key, or search a full `/tmp` without end, or hiding an open port behind a program called `darkpanel`.
- The check itself changing the host it looks at, such as by making the kernel load a module or starting a stopped service.

#### Mitigations

- Both reads that name a host answer `not_found` for one outside the caller's grants, the list leaves such a host out, and a test reads each of them as a member and looks for the other host in the answer (`internal/controller/api/scope.go`, `internal/controller/api/leak_test.go`).
- Secrets are dropped on the host. Of a password hash only the name of its method is sent, of an SSH key its type, length and fingerprint, and of sudo rules, units, containers and package sources no command, argument, environment variable or address. Private host keys are never opened. A test plants one secret of each kind and looks for it in the answer (`internal/modules/baseline/facts/whole_test.go`).
- The controller leaves the commands, and the path of a program that a unit starts, out of a report for everybody below admin on that host; the page does not decide it (`internal/modules/baseline/rules/remedy.go`, `internal/modules/baseline/controller/reads.go`).
- **Check now** asks for `operate` on the host. A host is checked once at a time, a good check that ended less than 10 seconds ago is not repeated, and one of the four places stays with the daily checks (`internal/modules/baseline/controller/checknow.go`, `internal/modules/baseline/controller/service.go`).
- Accepting a finding is a change that needs admin on the whole fleet and a reason, which everybody who may read the host sees with the name of who gave it. It carries the fingerprint and the severity that person saw, ends when the finding changes or becomes more severe, and stands in the audit log (`internal/modules/baseline/controller/decide.go`).
- A message holds the host's name and two numbers. The notifier refuses a subject of any other form (`internal/modules/notify/templates.go`).
- The controller applies every limit of the agent again and refuses facts above 1 MiB. It cuts names to 255 characters, replaces control characters and those that turn the direction of a text, keeps at most 50 open findings of a check, beside those that an admin accepted, and 1,000 waiting packages of a host, and recovers from a panic in one host's check (`internal/modules/baseline/rules/answers.go`, `internal/modules/baseline/controller/settle.go`, `internal/modules/baseline/controller/check.go`).
- A command is written from a fixed pattern. A word that holds a name from the host stands in single quotes as a whole, and a name with anything but printable ASCII, or one that would read as an option, gets no command (`internal/modules/baseline/rules/remedy.go`).
- The search for programs that start as root opens directories only, never through a link, stays on local file systems and ends after 30 seconds. Authorized keys are read through the reader that refuses links, pipes and foreign owners. A part that hangs costs its own checks only, and what is Darkpanel's own port is told by the program's file and the socket's owner, not by a name (`internal/modules/baseline/facts/walk.go`, `internal/platform/homefiles.go`, `internal/modules/baseline/facts/read.go`, `internal/modules/baseline/facts/ports.go`).
- The agent got no right to change anything for it: sshd may run with three more argument vectors, all of which print its settings (`internal/platform/exec_rules_system.go`). On a host without a loaded nf_tables no program is started that would load it (`internal/modules/firewall/bare.go`).
- A stopped Docker is asked nothing. While systemd waits at Docker's socket a connection would start it, so the reads look at `docker.socket` and `docker.service` first, and the checks that need Docker's answer read unknown. The firewall's status, the System page and the background tasks of the firewall and of Nginx Proxy Manager do the same, and so does the check whether Nginx Proxy Manager can be deployed (`internal/modules/firewall/docker_state.go`, `internal/modules/firewall/exposure_resource.go`, `internal/modules/baseline/facts/docker.go`, `internal/modules/npm/reconcile.go`, `internal/modules/npm/instance_deploy.go`, `internal/modules/system/res_docker.go`).

#### Residual risk

- A report is the host's own word. Whoever is root on a host can make it look healthy, so the check helps against neglect and not against somebody who is in already.
- Accepting a finding asks for no authenticator code, because it changes nothing on a host. A stolen admin session or API token can hide findings until somebody looks at the accepted ones. The owner accepted this.
- Everybody who may read a host sees its findings and why some were accepted, because operators have to act on them. The owner accepted this.
- The reports lie in clear text in `controller.db`, which only the controller's user can read. Backups of it are sealed.
- A check that passes says what it looked at and no more. It does not follow what a script starts, sees no firewall in front of the host, and does not look inside images; the user page lists these gaps.

### WireGuard networks

The `wireguard` module keeps encrypted networks between hosts, phones and laptops. The controller decides who is in a network, and the agent of each host sets up its own part as root. ADR 0024 records its decisions.

#### Threats

- A member, or a token below `admin`, that reads who is in a network and at which address, or that adds a device.
- Somebody on the internet who sends packets to the open UDP port of a host.
- A host that was broken into and reaches the others through the network, poses as one of them, or keeps them and the controller busy with new keys, false addresses and answers without end.
- A phone that was lost, or a host that was revoked or removed, and that goes on using the network.
- Whoever has the disk image of a host, the database of the controller or a backup of it, and joins a network with a key from there.
- A copy of a host that runs with the key of the original.
- A device that gets through one of its hosts to other hosts, to the networks of containers or to the internet.
- A change of a network that cuts an agent off from the controller, or the admin from the panel.
- A network that opens more than its form says: at a host whose firewall is off, or through published container ports.

#### Mitigations

- Every read and every change needs `admin`, also with an API token, and what a change records reads `[redacted]` for everybody else. Tests go over every action of the module (`internal/modules/wireguard/controller/actions.go`, `internal/modules/m14_wireguard_acceptance_test.go`, `internal/controller/api/m14_wireguard_acceptance_test.go`).
- WireGuard answers nobody who has no key it knows. The port is opened only on a host that others look for at an address (`internal/modules/wireguard/mesh/rules.go`).
- Each host makes its private key itself. It rests sealed in a file that only root can read, and stands in no answer, plan, error or log; a test looks for it in all of them (`internal/modules/wireguard/record.go`, `internal/modules/wireguard/apply_test.go`). The controller makes the private key of a device for one answer and stores it nowhere, and its database holds public keys only (`internal/modules/wireguard/controller/device.go`).
- The kernel takes a packet from a peer only when its source is the address of that peer, so nobody in a network can pose as another, and a host has only the peers that the controller names (`internal/platform/wg/apply.go`).
- A device is a peer of its own hosts alone, and a host passes nothing on for it or for another host. The unit of a network drops in the raw table of iptables what comes out of the tunnel for anybody but the host itself, before UFW and Docker see it: UFW's own rules let pings through a host that forwards, and Docker before version 28 let everybody reach a published port at the container's own address, one published on 127.0.0.1 too (`internal/modules/wireguard/unit.go`). A device reaches open ports only until an admin allows more.
- A key that another host has or had, or that a device has, is not taken, nor one that the host itself had before. One that nobody asked for is taken over after a day at the earliest or when an admin says so, and a host that needs a new one again and again waits longer each time, so neither one host nor two of them together can keep the others busy with new ones. The audit log names each (`internal/modules/wireguard/controller/keys.go`, `internal/modules/wireguard/controller/push.go`).
- Of an answer the controller takes 8 networks and 163 peers of each at most, and checks every key, address and time. The answer to whether a host can join is cut in the same way. An address that a host reports is only proposed to a person (`internal/modules/wireguard/controller/service.go`).
- A host that hangs delays the others by seconds and not by its deadlines: a pass goes on without it after ten seconds, a removal begins a new pass at once, and a change that takes more than a minute counts as refused and is tried less and less often (`internal/modules/wireguard/controller/push.go`, `internal/modules/wireguard/controller/service.go`).
- A host or device that was removed is dropped before anything else is done, also by a host that refuses the rest of a change or waits after a refusal. The page names every host that still lets a removed device in, and how to stop that by hand (`internal/modules/wireguard/controller/push.go`, `internal/modules/wireguard/apply.go`).
- The others drop a revoked host within a minute. When it is enrolled again it has to make a new key, also after its disk was put back, and nobody takes one that it used before, from the moment of the enrollment (`internal/modules/wireguard/controller/keys.go`, `internal/modules/wireguard/controller/wanted.go`).
- The record of a network names the host it was made for. A copy that was enrolled as another host does not bring the network up, and the controller takes it off (`internal/modules/wireguard/boot.go`, `internal/modules/wireguard/controller/service.go`).
- A change that would cut an agent off is refused without an override: by the controller, and once more by the host, which goes by its live connection (`internal/modules/wireguard/controller/lockout.go`, `internal/modules/wireguard/way.go`). One that ends the admin's own way to the panel fails the guard `wireguard.lockout`.
- The rules of a network go through the firewall module with its lockout guard, which the service never overrides. One that a person deleted is not put back unasked (`internal/modules/wireguard/controller/push.go`).
- The plan names every host whose firewall is off or is not managed, and every one that runs Docker, and the page names what each host lets in as it is (`internal/modules/wireguard/controller/plan.go`).
- An interface that Darkpanel did not make is listed and left alone. The agent speaks to the kernel itself and starts no program, no read makes the kernel load a module, and the parsers of its answers are fuzzed (`internal/platform/netlink`, `internal/platform/wg/device.go`, `internal/modules/wireguard/check.go`).

#### Residual risk

- Whoever has the controller decides who is in a network, and so reaches every port that the hosts open to it.
- A new network lets its hosts reach every port of each other. One host that is broken into then reaches all ports of the others, until an admin turns that off.
- A host that is offline, was revoked or has the module off goes on letting in a host or device that was removed, for as long as it runs.
- A restored controller lets in again who was removed since the backup, and cuts off who was added since. The release of the quarantine names the networks to look at, and the user guide says what to do.
- Published container ports follow the Docker integration of the firewall, which lets every private address in by default, those of a network too.
- The rule by which a host passes nothing on needs iptables, which UFW and Docker bring along. On a host without it, and after somebody emptied the raw table until the unit starts again, a host that forwards passes on what its firewall lets through.
- A copy of a host that runs as the original shares its connections. Every connection still looks right, because each of the two gets a part of the packets.
- Adding a device asks for no authenticator code. A stolen admin session or API token can let a device of the attacker in; the change stands in the audit log, and the device in the table.
- An operator of a host can delete the rules of its networks, which only closes ports, and can open ports on the interface of a network as on any other.
- Darkpanel cannot see a provider's firewall. It cannot know either which range a provider starts to use later, or from where an agent comes that was offline when the network was made.
- There are no preshared keys. Somebody who records the packets today could read them with a quantum computer later.
- A fault in the kernel's WireGuard could be reached from the internet at a host with an open port. Updates of the kernel close it.

### Headscale

The `headscale` module runs a control server for Tailscale's clients in a container on a host. Such a server is a root of trust: it decides for every host and device that has signed in who is in the network, what each reaches, how names resolve and, where Tailscale SSH is on, who gets a shell. ADR 0024 records its decisions.

#### Threats

- A viewer, an operator or a token below `admin` that reads the list of devices, makes a key, or signs a host in to a server of their own.
- An operator of the server's host, or whoever has the password of Nginx Proxy Manager's own pages, who leads the server's name to another server, stops or replaces its container, or puts one of their own on its network.
- A local user of the server's host who reads the key to the server's API on its way, or listens in the server's place.
- Somebody on the internet who calls the server's API, or fills it with sign-ins that nobody asked for.
- Somebody who sends an admin the code of their own device, or who finds a key that signs devices in.
- A host that joined and was then broken into.
- A break into the Headscale process, or into the Nginx Proxy Manager in front of it.
- An agent that lies about the server on its host, so that hosts join another one or the controller asks inner services.
- A control server that an admin named, and that attacks the agent which asks it.
- A changed container image, or a changed list of public relays.
- An old copy of the server's data, which brings back devices, keys and rules.

#### Mitigations

- Every read and every change needs `admin`, also with an API token, the reads of the controller serve fleet principals only, and what a change records is for admins alone. `tailscale.node.login` needs `admin` once its input names a control server. A test goes over every action of the module (`internal/modules/m14_headscale_acceptance_test.go`, `internal/modules/tailscale/node_login.go`).
- The proxy host, the certificate and the claim on the server's network belong to the publication. An operator can change none of them, an admin can only turn WebSockets on, and `headscale.server.unpublish` alone takes them away (`internal/modules/npm/proxyhost_edit.go`, `internal/modules/npm/network_claims.go`).
- The server's container and network carry Darkpanel's label. The Docker module changes neither of them nor what is on that network, and a restricted stack can use neither the network nor the volume (`internal/modules/docker/owned.go`, `internal/modules/stacks/policy.go`).
- The server uses no port of the host. The agent reaches it at its fixed address on the bridge between host and container, where only root can listen in, and before each connection Docker says that Darkpanel's own container runs and holds that address, so the key goes to no other program (`internal/modules/headscale/container.go`).
- `/api/v1` answers nobody without a key, whose secret part has 64 random characters. Metrics are off, the socket and the remote control port stay inside the container, and its log is bounded (`internal/modules/headscale/layout.go`, `internal/modules/headscale/container.go`).
- The image is pinned by digest. The server runs as an ordinary user without capabilities, with a read-only file system and `no-new-privileges`, and can write its data but not its configuration (`internal/modules/headscale/image.go`, `internal/modules/headscale/container.go`).
- A public name counts only when it shows the server's own public key. The controller asks it every 10 minutes, and each host asks it before a key is made (`internal/modules/tailscale/control/control.go`, `internal/modules/headscale/controller/service.go`).
- The probe of a name uses verified HTTPS on port 443, asks three fixed questions without a secret, follows no redirect and refuses link-local and metadata addresses. Of the answers only a state and a public key are kept (`internal/modules/tailscale/control/control.go`, `internal/netguard/netguard.go`).
- The controller adds hosts only to a server that it deployed or published itself, never to one that only an agent reports, and asks for that in the plan and again at the apply (`internal/modules/headscale/controller/join.go`). The name of such another server suggests no monitor and keeps no DNS record from being changed, and an address that an agent reports keeps a tunnel from it only inside the module's own ranges (`internal/modules/headscale/controller/names.go`, `internal/modules/headscale/known/known.go`).
- What one host answers holds up no other. An answer that cannot be stored, such as one with a time that no calendar has, is an error of that host alone (`internal/modules/headscale/controller/service.go`, `internal/modules/headscale/controller/store.go`).
- The key of a join works once, for one hour and for the chosen tags. It is sealed until the sign-in has used it, is shown to nobody, and is deleted when the sign-in fails (`internal/modules/headscale/controller/join.go`, `internal/modules/headscale/keys.go`). A key that an admin makes is shown once, and the server keeps a hash.
- The first access policy lets servers reach servers and not people's devices, and no device can give itself a tag or approve its own routes (`internal/modules/headscale/policy.go`).
- The form for a code says to add only a device in front of you. The change names the device, and its undo takes it out again (`internal/modules/headscale/register.go`).
- The key to the API rests sealed in the agent's database and is never sent to the controller. It lives 90 days and is renewed. When the server refuses it, as an old copy of the data does, every other API key is deleted with the renewal. A renewal that cannot delete a key that has to go fails, and is repeated until none is left (`internal/modules/headscale/apikey.go`).
- The server can go by a change of a device or of the policy that it refused, until it restarts. The change takes that back before it ends as failed, or says that it could not, so nobody takes a device for signed out that comes back later (`internal/modules/headscale/manage.go`).
- The copy of the data that an update makes holds the server's private key. Root alone can read it, one is kept, and it is deleted with the data, also what a killed write left of one (`internal/modules/headscale/update.go`).
- The agent reads Tailscale's list of public relays, checks every value and writes it to a file; the server itself downloads nothing (`internal/modules/headscale/relays.go`). Relays pass on only what the devices have encrypted for each other.
- The answers of the server, its log, its policy, the marker on its volume, the copy of its data and the codes that an admin pastes go through fuzzed parsers (`docs/security/parsers.md`).

#### Residual risk

- Root on the server's host reads the key to the API, admits devices and changes what every joined host lets in. The form for a new server proposes the controller's own host, and the one for a join says what a host gives away.
- Whoever controls the DNS record of the server's name can lead devices to another server. A host that joins through Darkpanel notices it by the public key. A laptop or a phone does not, and a device that is signed in takes the other server for its own once it restarts.
- Somebody on the internet can keep all 1,024 places for waiting sign-ins taken, 15 minutes each. Meanwhile nobody can be added by a code. Hosts join with keys, which need no place, and a person's device can be given one.
- Nginx Proxy Manager shares a network with the server. Whoever breaks into it could take the server's address there and read the key to the API, or pose as the server to new devices. It holds the certificates of the host as well.
- An operator of the server's host can close port 443 and cut the server off, but cannot take its place.
- No change asks for an authenticator code. A stolen admin session, or an API token with the scope `admin`, can let a device of the attacker in. The change stands in the audit log, and the device in the list.
- A host that was broken into reaches what the access policy and the firewalls of the others let it reach.
- A restored copy of the data brings back devices, join keys and rules that were deleted since. The plan says so before.
- A device that restarts while the server is down goes by the access rules that it stored last, which can be an hour old.

## Known residual risks

These risks stay open. The owner accepted the first four for this release after the security review; the last is inherent in resolving a name at a point in time.

- `Origin`: a request without an Origin header is accepted for a cookie session on an unsafe method through a runtime listener. The SameSite=Strict cookie and the HMAC CSRF token that every unsafe request must carry still guard it, and requiring Origin would add no attacker that those checks let through. The owner accepted this.
- `port 81`: NPM serves its admin login on port 81 and its API on port 3000 inside its container, on every interface, so any container on a network joined through the attach action reaches both; only the host side of port 81 is bound to loopback. The admin password is 32 random bytes and the pinned image offers no way to bind the ports to loopback, so a joined container gains an authentication surface and nothing more. The owner accepted this.
- `openpgp`: the `openpgp` package of `golang.org/x/crypto` carries advisory GO-2026-5932 and no tagged release carries the fix. Darkpanel imports nothing from it. The pin stays until a tagged release carries the fix. The owner accepted this.
- `enrollment budget`: the global enrollment budget is 60 requests a minute across all sources, so a peer that reaches the agent listener, on the tailnet by design, can use it up and block further enrollment for the rest of the minute. It affects enrollment only, and an enrollment token lasts one hour, so a sustained flood forces a new token. The owner accepted this.
- `forward host`: a forward host that is a DNS name is checked when the plan is made and again when it is applied, and a name that is re-pointed after it was applied is checked again only by the passes of `npm.reconcile`, which compare only the addresses NPM holds, so a name the caller controls can later resolve to one of NPM's addresses until the next pass whose lookups answer, and to the panel gateway, which no pass checks, without limit. nginx in NPM's container resolves a name that no container answers to through the DNS servers configured on the host, which can answer differently from the agent's own resolver, for example for a name only the host's `/etc/hosts` holds. The reloads around every join of NPM and the verification after every start of NPM close the ways to one of NPM's addresses that need no such name, a Docker alias the caller controls included, short of the residuals listed under Exposure's Residual risk; a name that nginx's resolver answers differently from the agent's still can reach one.

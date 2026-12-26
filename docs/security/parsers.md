# Parser inventory

Every parser of host-tool output, configuration files and untrusted input in the repository is listed here with the Go fuzz target that exercises it. `scripts/fuzz.sh` reads the `## Fuzzed parsers` table: `make fuzz` and `.github/workflows/fuzz.yml` run each target, and `scripts/fuzz.sh --check` fails when a row names a target that does not exist in its package or a fuzz target in `cmd/`, `internal/`, `release/` or `test/` has no row.

A cell never contains a pipe character. Several rows may name one `(Package, Target)` pair when one target covers several parsers. A target that needs a build tag lists it under Tags.

## Fuzzed parsers

| Parser | Input | Package | Target | Tags |
|---|---|---|---|---|
| `netfilter.Parse` | `*-save` output of iptables and ip6tables | `./internal/platform/netfilter` | `FuzzParse` | - |
| `netfilter.Key` | a rule parsed from `*-save` output | `./internal/platform/netfilter` | `FuzzParse` | - |
| `netfilter.ParseRestore` | `iptables-restore` input: the UFW files of one load | `./internal/platform/netfilter` | `FuzzParseRestore` | - |
| `netfilter.ParseNFT` | `nft list table` output of Docker's tables and Darkpanel's own | `./internal/platform/netfilter` | `FuzzParseNFT` | - |
| `netstat.parseEntry` | a line of `/proc/net/{tcp,udp}{,6}` | `./internal/platform/netstat` | `FuzzParseSocketLine` | - |
| `netstat.parseAddrPort` | an address and port field of `/proc/net/{tcp,udp}{,6}` | `./internal/platform/netstat` | `FuzzParseSocketLine` | - |
| `netstat.parseRoute` | an rtnetlink route message | `./internal/platform/netstat` | `FuzzParseMessage` | - |
| `netstat.parseAddress` | an rtnetlink address message | `./internal/platform/netstat` | `FuzzParseMessage` | - |
| `netstat.parseRule` | an rtnetlink policy rule message | `./internal/platform/netstat` | `FuzzParseMessage` | - |
| `netlink.parse` | netlink messages | `./internal/platform/netlink` | `FuzzParse` | - |
| `netlink.Walk` | the attributes of a netlink message | `./internal/platform/netlink` | `FuzzParse` | - |
| `wg.parseLink` | the kernel's answer about a network interface | `./internal/platform/wg` | `FuzzParseDevice` | - |
| `wg.parseDevice` | the kernel's answer about a WireGuard interface | `./internal/platform/wg` | `FuzzParseDevice` | - |
| `wg.ParseKey` | a WireGuard key, as a person typed it | `./internal/platform/wg` | `FuzzParseKey` | - |
| `mesh.ParseEndpoint` | the address of a host for its WireGuard network, as a person typed it | `./internal/modules/wireguard/mesh` | `FuzzParseEndpoint` | - |
| `wireguard.readRecord` | the record of a WireGuard network on its host | `./internal/modules/wireguard` | `FuzzRecord` | - |
| `wireguard.readSeen` | the saved addresses of a WireGuard network's peers | `./internal/modules/wireguard` | `FuzzRecord` | - |
| `wireguard.nameservers` | the DNS servers in a `resolv.conf` | `./internal/modules/wireguard` | `FuzzNameservers` | - |
| `platform.scanMarkers` | marked blocks in a file Darkpanel edits | `./internal/platform` | `FuzzMarkedBlocks` | - |
| `platform.replaceBlock` | marked blocks in a file Darkpanel edits | `./internal/platform` | `FuzzMarkedBlocks` | - |
| `platform.removeBlock` | marked blocks in a file Darkpanel edits | `./internal/platform` | `FuzzMarkedBlocks` | - |
| `platform.splitLines` | the text of a file Darkpanel edits | `./internal/platform` | `FuzzMarkedBlocks` | - |
| `platform.execMatchSshd` | the connection an `sshd -C` argument names | `./internal/platform` | `FuzzSshdConn` | - |
| `platform.execGateScript` | the text Darkpanel gives to `nft` to load | `./internal/platform` | `FuzzGateScript` | - |
| `sshdconf.Parse` | `sshd -T` and `sshd -G` output | `./internal/platform/sshdconf` | `FuzzParse` | - |
| `sysctlconf.Assignments` | the files of `sysctl.d`, and UFW's `sysctl.conf` | `./internal/platform/sysctlconf` | `FuzzAssignments` | - |
| `dockerapi.(*LogStream).Next` | the multiplexed log stream of the Docker Engine API | `./internal/platform/dockerapi` | `FuzzLogStream` | - |
| `dockerapi.parseVersion` | a Docker Engine API version string | `./internal/platform/dockerapi` | `FuzzCompareVersions` | - |
| `dockerapi.compareVersions` | two Docker Engine API version strings | `./internal/platform/dockerapi` | `FuzzCompareVersions` | - |
| `dockerapi.ClassifyRegistry` | the Docker Engine's words for what a registry answered | `./internal/platform/dockerapi` | `FuzzRegistryAnswer` | - |
| `dockerapi.RegistryDenied` | a line that Compose writes to stderr | `./internal/platform/dockerapi` | `FuzzRegistryAnswer` | - |
| `dockerapi.RegistryMissing` | a line that Compose writes to stderr | `./internal/platform/dockerapi` | `FuzzRegistryAnswer` | - |
| `tslocal.(*Prefs).UnmarshalJSON` | the preferences JSON of the Tailscale local API | `./internal/platform/tslocal` | `FuzzPrefsJSON` | - |
| `tslocal.(*Prefs).MarshalJSON` | the preferences JSON of the Tailscale local API | `./internal/platform/tslocal` | `FuzzPrefsJSON` | - |
| `compose.Parse` | `docker compose config --format json` output | `./internal/modules/docker/compose` | `FuzzParse` | - |
| `compose.Includes` | the Compose files of a project | `./internal/modules/docker/compose` | `FuzzParse` | - |
| `compose.NeverPulled` | the Compose files of a project | `./internal/modules/docker/compose` | `FuzzParse` | - |
| `docker.containerDetailOf` | container inspect JSON of the Docker Engine API | `./internal/modules/docker` | `FuzzContainerDetail` | - |
| `docker.envVars` | the environment of a container inspect document | `./internal/modules/docker` | `FuzzContainerDetail` | - |
| `docker.redactArgs` | the command line of a container inspect document | `./internal/modules/docker` | `FuzzContainerDetail` | - |
| `docker.redactLabels` | the labels of a container inspect document | `./internal/modules/docker` | `FuzzContainerDetail` | - |
| `engine.ParseAPIVersion` | the Docker Engine API version string | `./internal/modules/docker/engine` | `FuzzParseAPIVersion` | - |
| `registryauth.Normalize` | the name an admin types for a container registry | `./internal/modules/docker/registryauth` | `FuzzReference` | - |
| `registryauth.Of` | an image reference of a container, a Compose project or an action | `./internal/modules/docker/registryauth` | `FuzzReference` | - |
| `registryauth.refusedServices` | what a failed `docker compose` pull writes to stderr | `./internal/modules/docker/registryauth` | `FuzzRefusedServices` | - |
| `logfilter.(*Filter).Push` | container log bytes | `./internal/modules/docker/logfilter` | `FuzzFilterChunking` | - |
| `logfilter.(*Filter).Flush` | container log bytes | `./internal/modules/docker/logfilter` | `FuzzFilterChunking` | - |
| `model.ParseTuple` | `### tuple ###` lines of UFW rule files | `./internal/modules/firewall/model` | `FuzzParseTuple` | - |
| `model.ParseTag` | the comment of a UFW rule | `./internal/modules/firewall/model` | `FuzzParseTag` | - |
| `conf.Read` | `ufw.conf`, `/etc/default/ufw` and `sysctl.conf` | `./internal/modules/firewall/conf` | `FuzzReadFiles` | - |
| `conf.parseShell` | `ufw.conf` and `/etc/default/ufw` | `./internal/modules/firewall/conf` | `FuzzReadFiles` | - |
| `conf.parseSysctl` | `sysctl.conf` | `./internal/modules/firewall/conf` | `FuzzReadFiles` | - |
| `conf.ConfiguredIPv6` | `/etc/default/ufw` | `./internal/modules/firewall/conf` | `FuzzConfiguredIPv6` | - |
| `conf.SysctlKey` | a `sysctl.conf` key | `./internal/modules/firewall/conf` | `FuzzConfiguredIPv6` | - |
| `loaded.parseNFTTables` | `nft list tables` output | `./internal/modules/firewall/loaded` | `FuzzParseNFTTable` | - |
| `loaded.parseNFTTable` | `nft list table` output | `./internal/modules/firewall/loaded` | `FuzzParseNFTTable` | - |
| `loaded.toolVariant` | `iptables --version` output | `./internal/modules/firewall/loaded` | `FuzzToolVariant` | - |
| `firewall.installedVersion` | `/var/lib/dpkg/status` | `./internal/modules/firewall` | `FuzzInstalledVersion` | - |
| `firewall.upstreamAtLeast` | a Debian package version | `./internal/modules/firewall` | `FuzzInstalledVersion` | - |
| `dockerfw.BlockOf` | the marked block in `after.rules` and `after6.rules` | `./internal/modules/firewall/dockerfw` | `FuzzBlock` | - |
| `dockerfw.WithBlock` | the marked block in `after.rules` and `after6.rules` | `./internal/modules/firewall/dockerfw` | `FuzzBlock` | - |
| `dockerfw.WithoutBlock` | the marked block in `after.rules` and `after6.rules` | `./internal/modules/firewall/dockerfw` | `FuzzBlock` | - |
| `dockerfw.ReadDaemon` | `/etc/docker/daemon.json`, or the file that Docker's command line names | `./internal/modules/firewall/dockerfw` | `FuzzDaemonBackend` | - |
| `dockerfw.PinBackend` | `/etc/docker/daemon.json` | `./internal/modules/firewall/dockerfw` | `FuzzDaemonBackend` | - |
| `dockerfw.UnpinBackend` | `/etc/docker/daemon.json` | `./internal/modules/firewall/dockerfw` | `FuzzDaemonBackend` | - |
| `dockerread.NextStart` | `docker.service`, its drop-ins, the running Docker daemon's command line and its file | `./internal/modules/firewall/dockerread` | `FuzzNextStart` | - |
| `dockerread.execStarts` | `docker.service` and its drop-ins | `./internal/modules/firewall/dockerread` | `FuzzNextStart` | - |
| `dockerread.splitWords` | the start command in `docker.service` | `./internal/modules/firewall/dockerread` | `FuzzNextStart` | - |
| `dockerread.parseOptions` | the options of the Docker daemon on its command line | `./internal/modules/firewall/dockerread` | `FuzzNextStart` | - |
| `predict.Edit` | `ufw` command arguments applied to the UFW rule files | `./internal/modules/firewall/predict` | `FuzzEdit` | - |
| `predict.parseVector` | the rule vector of a `ufw` command | `./internal/modules/firewall/predict` | `FuzzEdit` | - |
| `predict.ufwDefaults` | the default policies of `/etc/default/ufw` | `./internal/modules/firewall/predict` | `FuzzSetDefault` | - |
| `predict.setDefault` | the default policies of `/etc/default/ufw` | `./internal/modules/firewall/predict` | `FuzzSetDefault` | - |
| `eval.Evaluate` | a ruleset that `netfilter.Parse` accepts | `./internal/modules/firewall/eval` | `FuzzEvaluate` | - |
| `eval.Unmodelled` | a ruleset that `netfilter.Parse` accepts | `./internal/modules/firewall/eval` | `FuzzEvaluate` | - |
| `tailscale.readOSRelease` | `/etc/os-release` | `./internal/modules/tailscale` | `FuzzReadOSRelease` | - |
| `tailscale.installedVersion` | `/var/lib/dpkg/status` | `./internal/modules/tailscale` | `FuzzDpkgStatus` | - |
| `tailscale.keyringFingerprints` | an OpenPGP keyring | `./internal/modules/tailscale` | `FuzzKeyringFingerprints` | - |
| `tailscale.loginError` | the health lines of `tailscaled`, which quote a control server | `./internal/modules/tailscale` | `FuzzLoginError` | - |
| `tailscale.clientVersion` | the version that `tailscaled` names | `./internal/modules/tailscale` | `FuzzClientVersion` | - |
| `stun.Parse` | STUN replies | `./internal/modules/tailscale/stun` | `FuzzParse` | - |
| `stun.decodeAddress` | the address attributes of STUN replies | `./internal/modules/tailscale/stun` | `FuzzParse` | - |
| `control.ParseServer` | a control server, as a person typed it | `./internal/modules/tailscale/control` | `FuzzParseServer` | - |
| `hsapi.decode` | the answers of a Headscale server | `./internal/modules/headscale/hsapi` | `FuzzAnswer` | - |
| `hsapi.refusal` | the answers of a Headscale server | `./internal/modules/headscale/hsapi` | `FuzzAnswer` | - |
| `headscale.addCacheLine` | the access policy of a Headscale server | `./internal/modules/headscale` | `FuzzPolicyFacts` | - |
| `headscale.apiKeyOf` | what `headscale apikeys create` prints | `./internal/modules/headscale` | `FuzzAPIKeyOutput` | - |
| `headscale.lastErrorLine` | the log of the Headscale container | `./internal/modules/headscale` | `FuzzLogLine` | - |
| `headscale.policyFacts` | the access policy of a Headscale server | `./internal/modules/headscale` | `FuzzPolicyFacts` | - |
| `headscale.readMarker` | `darkpanel.json` on a volume that an earlier server or a backup left | `./internal/modules/headscale` | `FuzzMarker` | - |
| `headscale.registrationCode` | the code or the link that an admin pastes to let a device in | `./internal/modules/headscale` | `FuzzRegistrationCode` | - |
| `headscale.relayRegions` | Tailscale's list of public relays | `./internal/modules/headscale` | `FuzzRelayList` | - |
| `headscale.whole` | the archive of a Headscale server's data that Docker makes before an update | `./internal/modules/headscale` | `FuzzCopy` | - |
| `hsapi.(Identity).checked` | the release and the public key that a Headscale server names | `./internal/modules/headscale/hsapi` | `FuzzAnswer` | - |
| `control.(*Result).classify` | what a control server answers to a probe | `./internal/modules/tailscale/control` | `FuzzProbeAnswer` | - |
| `policy.Apply` | a tailnet policy file in HuJSON and the edits to patch into it | `./internal/modules/tailnet/policy` | `FuzzApply` | - |
| `policy.pointerTokens` | a JSON pointer of a policy edit | `./internal/modules/tailnet/policy` | `FuzzApply` | - |
| `policy.Canonical` | a tailnet policy file in HuJSON | `./internal/modules/tailnet/policy` | `FuzzCanonical` | - |
| `policy.Diff` | two tailnet policy files in HuJSON | `./internal/modules/tailnet/policy` | `FuzzCanonical` | - |
| `derp.parseDERPMap` | the DERP map in a tailnet policy, as HuJSON | `./internal/modules/derp` | `FuzzParseDERPMap` | - |
| `artifact.ParseManifest` | the derper manifest | `./internal/modules/derp/artifact` | `FuzzParseManifest` | - |
| `server.ParseCert` | a certificate in PEM form | `./internal/modules/derp/server` | `FuzzParseCert` | - |
| `ingress.(*Config).UnmarshalJSON` | the ingress configuration of a Cloudflare tunnel, as JSON | `./internal/modules/cloudflare/ingress` | `FuzzConfigJSON` | - |
| `ingress.(*Rule).UnmarshalJSON` | one ingress rule of a Cloudflare tunnel, as JSON | `./internal/modules/cloudflare/ingress` | `FuzzConfigJSON` | - |
| `ingress.Hash` | an ingress configuration of a Cloudflare tunnel | `./internal/modules/cloudflare/ingress` | `FuzzConfigJSON` | - |
| `cloudflare.serviceHost` | the service URL of a tunnel ingress rule | `./internal/modules/cloudflare` | `FuzzServiceHost` | - |
| `cloudflare.legacyIPv4` | the host of a tunnel service URL | `./internal/modules/cloudflare` | `FuzzServiceHost` | - |
| `cloudflare.serviceProblem` | the service URL of a tunnel ingress rule | `./internal/modules/cloudflare` | `FuzzServiceHost` | - |
| `records.ParseText` | the text typed for a TXT record, plain or as quoted strings | `./internal/modules/cloudflare/records` | `FuzzParseText` | - |
| `records.readStrings` | the quoted strings of a TXT record in a Cloudflare answer | `./internal/modules/cloudflare/records` | `FuzzParseText` | - |
| `records.ParseName` | the name typed for a DNS record | `./internal/modules/cloudflare/records` | `FuzzParseName` | - |
| `proxy.CheckUpstream` | the forward host of an NPM proxy host | `./internal/modules/npm/proxy` | `FuzzCheckUpstream` | - |
| `proxy.parseNginxIPv4` | the forward host of an NPM proxy host | `./internal/modules/npm/proxy` | `FuzzCheckUpstream` | - |
| `proxy.parseInetAton` | the forward host of an NPM proxy host | `./internal/modules/npm/proxy` | `FuzzCheckUpstream` | - |
| `update.ParseVersion` | a version in the release index | `./internal/update` | `FuzzParseVersion` | - |
| `update.Compare` | two versions in the release index | `./internal/update` | `FuzzParseVersion` | - |
| `update.checksumFor` | `checksums.txt` of a release | `./internal/update` | `FuzzChecksumFor` | - |
| `update.extractBinary` | a release tarball | `./internal/update` | `FuzzExtractBinary` | - |
| `releasetool.parseVersion` | a version given to the release tooling | `./release/releasetool` | `FuzzParseVersion` | - |
| `releasetool.parseTag` | a release tag | `./release/releasetool` | `FuzzParseVersion` | - |
| `releasetool.compare` | two versions given to the release tooling | `./release/releasetool` | `FuzzParseVersion` | - |
| `releasetool.keyID` | a minisign signature file | `./release/releasetool` | `FuzzKeyID` | - |
| `transport.ParseBootstrap` | the enrollment bundle | `./internal/transport` | `FuzzParseBootstrap` | - |
| `transport.ParseToken` | an enrollment token | `./internal/transport` | `FuzzParseToken` | - |
| `harness.ParsePorts` | `nmap -oG -` output | `./test/harness` | `FuzzParsePorts` | harness |
| `harness.m3dParsePortEntry` | a port entry of `nmap -oG -` output | `./test/harness` | `FuzzParsePorts` | harness |
| `hostinfo.parseOSRelease` | `/etc/os-release` | `./internal/modules/hostinfo` | `FuzzParseOSRelease` | - |
| `hostinfo.parseCPUInfo` | `/proc/cpuinfo` | `./internal/modules/hostinfo` | `FuzzParseCPUInfo` | - |
| `hostinfo.parseMemInfo` | `/proc/meminfo` | `./internal/modules/hostinfo` | `FuzzParseMemInfo` | - |
| `hostinfo.parseLoadAvg` | `/proc/loadavg` | `./internal/modules/hostinfo` | `FuzzParseLoadAvg` | - |
| `hostinfo.parseUptime` | `/proc/uptime` | `./internal/modules/hostinfo` | `FuzzParseUptime` | - |
| `users.records` | the lines of `/etc/passwd`, `/etc/shadow` and `/etc/group` | `./internal/modules/users` | `FuzzAccountLines` | - |
| `users.passwdLine` | a line of `/etc/passwd` | `./internal/modules/users` | `FuzzAccountLines` | - |
| `users.shadowLine` | a line of `/etc/shadow` | `./internal/modules/users` | `FuzzAccountLines` | - |
| `users.groupLine` | a line of `/etc/group` | `./internal/modules/users` | `FuzzAccountLines` | - |
| `users.number` | a number in the account databases | `./internal/modules/users` | `FuzzAccountLines` | - |
| `users.passwordField` | the password field of `/etc/shadow` and `/etc/passwd` | `./internal/modules/users` | `FuzzScheme` | - |
| `users.hostListed` | the host part of an `AllowUsers` or `DenyUsers` entry | `./internal/modules/users` | `FuzzHostListed` | - |
| `users.ipv4Network` | an address or network in an `AllowUsers` or `DenyUsers` entry | `./internal/modules/users` | `FuzzHostListed` | - |
| `system.ParseSim` | `apt-get -s` simulation output | `./internal/modules/system` | `FuzzParseSim` | - |
| `system.parseSimOp` | an action line of `apt-get -s` output | `./internal/modules/system` | `FuzzParseSim` | - |
| `system.simOrigins` | the archives of an `apt-get -s` action line | `./internal/modules/system` | `FuzzParseSim` | - |
| `system.failedSourcesOf` | `apt-get update` output | `./internal/modules/system` | `FuzzAptOutput` | - |
| `system.strictRefresh` | `apt-get update` output of the Docker source | `./internal/modules/system` | `FuzzAptOutput` | - |
| `system.fetchOrSignature` | a `W:` or `E:` line of `apt-get update` output | `./internal/modules/system` | `FuzzAptOutput` | - |
| `system.failureDetail` | the output of a failed apt or dpkg run | `./internal/modules/system` | `FuzzAptOutput` | - |
| `system.classifyApt` | the output of a failed apt or dpkg run | `./internal/modules/system` | `FuzzAptOutput` | - |
| `system.splitDebVersion` | a Debian package version | `./internal/modules/system` | `FuzzDebVersionCompare` | - |
| `system.debVersionCompare` | two Debian package versions | `./internal/modules/system` | `FuzzDebVersionCompare` | - |
| `system.parseDpkgQuery` | `dpkg-query -W` output | `./internal/modules/system` | `FuzzParseDpkgQuery` | - |
| `system.parseAptPolicy` | `apt-cache policy` output | `./internal/modules/system` | `FuzzParseAptPolicy` | - |
| `system.(module).originOf` | an archive in `apt-cache policy` output, and the head of its `Release` file | `./internal/modules/system` | `FuzzParseAptPolicy` | - |
| `system.readOSRelease` | `/etc/os-release` | `./internal/modules/system` | `FuzzHostFiles` | - |
| `system.parseUptime` | `/proc/uptime` | `./internal/modules/system` | `FuzzHostFiles` | - |
| `system.parseRebootPkgs` | `/run/reboot-required.pkgs` | `./internal/modules/system` | `FuzzHostFiles` | - |
| `system.debianRunningKernel` | `/proc/version` | `./internal/modules/system` | `FuzzHostFiles` | - |
| `system.securityRelease` | the head of a `Release` or `InRelease` file in `/var/lib/apt/lists` | `./internal/modules/system` | `FuzzHostFiles` | - |
| `system.mentionsDockerRepo` | an apt source file | `./internal/modules/system` | `FuzzHostFiles` | - |
| `system.parseShowhold` | `apt-mark showhold` output | `./internal/modules/system` | `FuzzCommandLists` | - |
| `system.parseNeedrestart` | `needrestart -b` output | `./internal/modules/system` | `FuzzCommandLists` | - |
| `system.parsePkgnames` | `apt-cache pkgnames` output | `./internal/modules/system` | `FuzzCommandLists` | - |
| `system.parseAptConfigDump` | `apt-config dump` output | `./internal/modules/system` | `FuzzCommandLists` | - |
| `system.periodicDays` | an `APT::Periodic` interval in `apt-config dump` output | `./internal/modules/system` | `FuzzCommandLists` | - |
| `system.auditLines` | `dpkg --audit` output | `./internal/modules/system` | `FuzzCommandLists` | - |
| `backup.formatReadHeader` | the header of a `.dpbk` backup file | `./internal/controller/backup` | `FuzzReadHeader` | - |
| `backup.formatEncodeHeader` | the header of a `.dpbk` backup file | `./internal/controller/backup` | `FuzzReadHeader` | - |
| `backup.frameNewReader` | the frames of a `.dpbk` backup file | `./internal/controller/backup` | `FuzzFrames` | - |
| `backup.formatReadMembers` | the members of the frames of a `.dpbk` backup file | `./internal/controller/backup` | `FuzzFrames` | - |
| `backup.decodeJournal` | the restore journal | `./internal/controller/backup` | `FuzzDecodeJournal` | - |
| `backup.checkJournal` | the restore journal | `./internal/controller/backup` | `FuzzDecodeJournal` | - |
| `secret.(*Sealer).Open` | a sealed value from the database | `./internal/core/secret` | `FuzzOpen` | - |
| `secret.RedactJSON` | an audit or journal record in JSON | `./internal/core/secret` | `FuzzRedactJSON` | - |
| `cloud.(*Client).retryAfter` | the `Retry-After` header of a cloud API response | `./internal/controller/cloud` | `FuzzRetryAfter` | - |
| `events.ParseID` | the `Last-Event-ID` request header | `./internal/controller/events` | `FuzzParseID` | - |
| `cli.printEvents` | the server-sent event stream of the controller | `./internal/cli` | `FuzzPrintEvents` | - |
| `install.CheckAgentAddress` | the agent address flag of a unit file | `./internal/install` | `FuzzCheckAgentAddress` | - |
| `metrics.parseProcStat` | the aggregate cpu line of `/proc/stat` | `./internal/modules/metrics` | `FuzzProcStat` | - |
| `metrics.parseMeminfo` | `/proc/meminfo` | `./internal/modules/metrics` | `FuzzMeminfo` | - |
| `metrics.parseLoadavg` | `/proc/loadavg` | `./internal/modules/metrics` | `FuzzLoadavg` | - |
| `metrics.parseNetDev` | `/proc/net/dev` | `./internal/modules/metrics` | `FuzzNetDev` | - |
| `metrics.parseMounts` | `/proc/self/mounts`, with its octal escapes | `./internal/modules/metrics` | `FuzzMounts` | - |
| `databases.parseDumpList` | the list of a PostgreSQL dump, as `pg_restore -l` prints it | `./internal/modules/databases` | `FuzzDumpList` | - |
| `databases.ChooseLoad` | the list of a PostgreSQL dump, as `pg_restore -l` prints it | `./internal/modules/databases` | `FuzzDumpList` | - |
| `databases.scanNames` | the rights, policies, user mappings and views of a PostgreSQL dump, as `pg_restore` prints them | `./internal/modules/databases` | `FuzzDumpNames` | - |
| `rules.DecodeFacts` | the facts an agent sends for the security check | `./internal/modules/baseline/rules` | `FuzzJudge` | - |
| `rules.Clean` | every answer of an agent that the security check judges | `./internal/modules/baseline/rules` | `FuzzJudge` | - |
| `rules.Judge` | every answer of an agent that the security check judges | `./internal/modules/baseline/rules` | `FuzzJudge` | - |
| `check.ParseTarget` | the target of a monitor, as a person typed it | `./internal/modules/monitors/check` | `FuzzTarget` | - |
| `check.ParseStatus` | the status codes a monitor accepts, as a person typed them | `./internal/modules/monitors/check` | `FuzzTarget` | - |
| `check.judge` | the certificates of a monitored server | `./internal/modules/monitors/check` | `FuzzCertificate` | - |
| `check.issuerText` | the issuer in the certificate of a monitored server | `./internal/modules/monitors/check` | `FuzzCertificate` | - |
| `check.parseEcho` | ICMP packets that reach the host while it pings | `./internal/modules/monitors/check` | `FuzzEcho` | - |
| `check.find` | the answer of a monitored server | `./internal/modules/monitors/check` | `FuzzFinder` | - |
| `controller.accepted` | what a host answers about the checks of monitors | `./internal/modules/monitors/controller` | `FuzzAnswer` | - |
| `facts.parseMounts` | `/proc/self/mountinfo`, with its octal escapes | `./internal/modules/baseline/facts` | `FuzzMounts` | - |
| `facts.(*sudoers).define` | the aliases and defaults of `/etc/sudoers` and the files it includes | `./internal/modules/baseline/facts` | `FuzzSudoers` | - |
| `facts.(*sudoers).allowed` | the rules of `/etc/sudoers` and the files it includes | `./internal/modules/baseline/facts` | `FuzzSudoers` | - |
| `facts.network` | an address or a network in a list of hosts of `/etc/sudoers` | `./internal/modules/baseline/facts` | `FuzzSudoers` | - |
| `facts.unsignedLines` | `/etc/apt/sources.list` and `*.list` files | `./internal/modules/baseline/facts` | `FuzzSources` | - |
| `facts.unsignedEntries` | `*.sources` files of apt | `./internal/modules/baseline/facts` | `FuzzSources` | - |
| `facts.parseUnit` | unit files and drop-ins of systemd | `./internal/modules/baseline/facts` | `FuzzUnit` | - |
| `facts.splitWords` | a command line in a unit file | `./internal/modules/baseline/facts` | `FuzzUnit` | - |
| `facts.streamPorts` | the `ListenStream=` lines of a socket unit | `./internal/modules/baseline/facts` | `FuzzUnit` | - |
| `facts.warnedAddresses` | the warnings of the Docker Engine about its own settings | `./internal/modules/baseline/facts` | `FuzzWarnings` | - |
| `facts.assignments` | `/etc/os-release` and `/etc/default/ssh` | `./internal/modules/baseline/facts` | `FuzzHostFiles` | - |
| `facts.namedPorts` | the ports in `sshd -T` output | `./internal/modules/baseline/facts` | `FuzzHostFiles` | - |
| `facts.installedPackages` | `dpkg-query -W` output | `./internal/modules/baseline/facts` | `FuzzHostFiles` | - |
| `facts.uncheckedSettings` | `apt-config dump` output | `./internal/modules/baseline/facts` | `FuzzHostFiles` | - |
| `facts.mayMatch` | `/etc/ssh/sshd_config` and the files of `/etc/ssh/sshd_config.d`, for a `Match` block | `./internal/modules/baseline/facts` | `FuzzHostFiles` | - |
| `backups.loadErrors` | what `pg_restore` writes to stderr, with the words of code in the database | `./internal/modules/backups` | `FuzzLoadErrors` | - |

## Not fuzzed

| Parser | Input | Reason |
|---|---|---|
| Typed JSON decoding of provider API responses | Docker, Tailscale, Cloudflare and Nginx Proxy Manager API responses, and the JSON of the agent's mTLS peer | `encoding/json` decodes into typed structs; there is no hand-written parser |
| `systemd` state through D-Bus | unit and job state from systemd | typed D-Bus decoding, not a text grammar |
| `auth.parsePHC` | password hashes in Darkpanel's database | written only by Darkpanel |
| Firewall journal state | the firewall journal rows | written only by Darkpanel |
| `update.ReadRecord` | update transaction records under the update directory | root-owned state that only Darkpanel writes |
| `system.(module).failedSources` | the failed-sources file under Darkpanel's state directory | written only by Darkpanel's refresh action |
| `system.(module).dockerDataRoot` | `/etc/docker/daemon.json` | `encoding/json` decodes into a typed struct; there is no hand-written parser |
| `ValidateStaged` | the staged update binary and its record | root-owned state that only Darkpanel writes |
| Release index decoding (`update` source `releases.json`) | the release index of the update mirror | `encoding/json` decodes into typed structs after a size bound, and the format version is checked; there is no hand-written parser |
| OIDC discovery, token response and ID token (`auth.FinishOIDC`) | the configured OIDC provider's answers | parsed and verified by the third-party `github.com/coreos/go-oidc/v3` and `golang.org/x/oauth2`; Darkpanel decodes only the verified ID token's claims into a typed struct |
| OIDC state and sign-in ticket cookies (`auth.openJSON`) | cookies the browser returns | sealed by the controller's AEAD sealer; a cookie that does not open is refused before `encoding/json` reads it |
| Signature parsing in `update.VerifyChecksums` | the minisign signatures of `checksums.txt` from the update mirror | parsed and verified by the third-party `aead.dev/minisign`; Darkpanel's own code only compares the parsed algorithm and trusted comment |
| `backup.Read` as a whole | a `.dpbk` backup file | every input runs Argon2id at 64 MiB or more, so the header and the frames are fuzzed separately by `FuzzReadHeader` and `FuzzFrames` |
| Process ownership in `netstat` | `/proc/<pid>/fd` links | a file walk without a text grammar |
| `held` | a single value read from the host | no grammar beyond `strings.TrimSpace` |
| `lastLine` | the last line of a command's output | no grammar beyond `strings.TrimSpace` |
| `legacyTables` | a single value read from the host | no grammar beyond `strings.TrimSpace` |
| `dockerread.DaemonPID` | `/run/docker.pid` | no grammar beyond `strconv.Atoi` |
| `readRPFilter` | a sysctl value | no grammar beyond `strconv.Atoi` |
| `readSysctl` | a sysctl value | no grammar beyond `strconv.Atoi` |
| `LoadPins` | `images.json` | repository-owned input |
| Command-line flags | arguments of `darkpanel` commands | parsed by cobra |

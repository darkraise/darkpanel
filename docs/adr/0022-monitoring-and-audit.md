# ADR 0022: Monitoring and audit

**Requirements:** none

## Status

Proposed

## Context

Two features run checks on a schedule: the monitors and the security check. This
record states what they add to the earlier decisions.

The monitors watch websites, ports, certificates and machines. One host of the
fleet, the place of a monitor, checks its target every minute or at another
interval, and the controller tells people what changed. That is new in five
ways. A check every minute is too much for a journal that keeps every action,
yet a way to ask any address from any host must not go without a trace. People
name the addresses, and many of them are private, next to services that only
the place reaches. A place that loses its own line sees all of its targets
fail. The results come by the hundred thousand a day. And a machine without a
clock of its own starts with a time of months ago, by which certificates would
be judged and history deleted.

The security check (`baseline`) looks at every host once a day and says what
lets an attacker in or keeps a problem hidden. It needs facts that no module
answers, such as accounts Darkpanel does not manage, sudo rules and the files
that root runs. Its rules change more often than agents are updated. What it
finds is a list of a host's weaknesses, which not everybody may see, and its
source is the host itself, which may be the one that was broken into.

ADR 0018 classes every controller-side read by how it relates to host data and
gives members scopes on single hosts. A change on the controller, and a read
above the scope `read`, need their scope on the whole fleet. Somebody who
operates one host could therefore not ask for a check of it.

## Decision

For the monitors:

- **The controller decides, and a place only measures.** The service
  `monitors.run` keeps definitions, schedule, states, history and alerts in the
  controller's database, and one goroutine takes every decision. An agent gets
  batches of checks and answers what it measured. It has no table, no file and
  no background task for them, so nothing has to be kept in step and nothing is
  left behind.
- **Checks are ordinary reads without a route.** An ordinary read leaves no
  entry in the journal. `monitors.check.run` is one, with up to 100 checks. The
  flag `core.ActionSpec.ServiceOnly` leaves it without a route, a command and
  an API page, because an API token could otherwise search the network of a
  host unseen. What a person tests goes through `monitors.check.try`, an
  internal read, whose audit entry names the caller and the hosts and ports.
- **The service ticks every 10 seconds.** A check that failed is repeated after
  20 seconds, so three of them take 40. A place starts the checks of the
  schedule 100 ms apart and has 64 open at most. Of the 16 streams of its
  session the schedule may hold 3 and the button **Check now** one. In a test
  with a real agent the checks of 200 monitors at 30 seconds, 20 of them
  without an answer, began 16 seconds late at most, and the agent grew by about
  3 MB.
- **Three address policies, asked at the moment of the dial.** They are in
  `internal/netguard`. `Public` is the rule of `derp.node.probe`. `Named` is
  for what an admin names: private, tailnet and loopback addresses too, but no
  link-local, multicast, reserved or metadata address. `NamedPublic` is for the
  redirects of a public server and allows public addresses only. The dialer
  asks with the address it is about to use, so neither a redirect nor a name
  that changes its answer gets past them.
- **A failure that the way can cause needs a proof.** When no answer comes, the
  target can be dead or the place cut off. The failure counts against the
  target only when another target that the place reaches in the same way
  answered at the same moment. Two targets on the internet are reached in the
  same way, and so are two on the tailnet; for a private address any other
  target counts. IPv4 and IPv6 are two ways on the internet and inside, because a
  place can lose one of them alone, while a tailnet carries both through one
  tunnel. A check that failed over both families is compared with either. Lookups
  of names are compared with each other likewise. When none answers any more, the
  place is cut off: its monitors are not measured, and one alert names the place,
  and the family when only one is gone. A place can lack IPv6 for weeks, so the
  loss of the other family is told as well, and monitors that failed before tell
  nothing about one that fails now. Where no other monitor can tell, the monitor
  goes down, and its message says so. No third party is asked to find out.
- **Every address of a name keeps its certificate.** Several servers can stand
  behind one name or one address, and a message that the certificate was renewed
  says that the work is done. So the controller remembers what up to 8 addresses
  showed, and the certificate that ends first counts. An address has a later one
  after two checks in a row, but after 60 checks and an hour once it has gone back
  to the earlier one. That a certificate has ended is told once, by its own alert,
  because the monitor goes down and up again while only one of several servers
  shows it.
- **The time is checked before it is used.** After a start the service takes no
  checks until the kernel calls the clock synchronised or the time is close to
  that of the newest stored check. It waits 10 minutes at most, and not at all
  when no check is stored. Reads leave out what is dated later than now, and it
  is deleted only while the kernel calls the clock synchronised. What is too
  old is deleted only when the time has passed one of the two checks, or once
  the service has run for longer than the data is kept. The controller's unit
  must therefore get neither `ProtectClock=yes` nor a system call filter
  without `@clock`: both keep it from asking the kernel.
- **Stored times are integers.** The module's tables hold Unix seconds and
  count hours and days from 1970 in UTC, where other modules store text. A day
  of 200 monitors is 288,000 results and takes 5 MB; with ids and times as text
  it was 26 MB.

For the security check:

- **Facts on the agent, judgement on the controller.** The agent has one read,
  `baseline.host.facts`, which answers what is there and not whether that is
  good. The rules are Go code on the controller, so a list, a date or a text
  changes with the controller alone. The packages and kernel keys to look for
  come with the read's input, so a later rule set can ask an older agent for
  more. The agent drops secrets before it answers: of a password only the name
  of its method, of a key its type, length and fingerprint.
- **Each part of the facts stands alone.** It has its own time limit. A part
  that fails, does not end or reaches the limit of its list is named with the
  reason, and only the checks that need it become unknown. Unknown is never
  counted as passed, on no page and in no number.
- **Numbered rule sets.** The rules carry one number, and each check the number
  of the set that last changed what it finds. The first run of a newer set sends
  no message for the checks it changed: the rules changed, and not the host.
- **An answer of a host is not trusted.** The controller applies every limit of
  the agent again, cuts names and replaces their control characters, keeps at
  most 50 open findings of a check beside those that are accepted, and recovers
  from a panic in one host's run. The commands it shows an admin come from fixed
  patterns. A name from the host stands in them in single quotes, and one with
  anything but printable ASCII gets no command.
- **A read whose handler asks for `operate`.** `baseline.report.check`, the
  button **Check now**, is a read of the class `input`, and its handler requires
  `operate` on the host it names. It changes nothing on the host, hands it to
  the running service and answers at once; the report says when the check is
  done. A read may do this when its input names its hosts and what it starts
  only reads.
- **Services read resources.** `ext.Deps.Resources` lets a controller service
  read a module's resource on a host, as it can already read actions through the
  dispatcher. It checks no scope and refuses a module that is off or unavailable.
  The service acts as `system:baseline.check`, with the scope `admin` for the
  facts and `read` for everything else.
- **One report and no history.** Findings, acceptances and the first day of each
  are rows; older reports are not kept. An acceptance holds a fingerprint of
  what was found and its severity, and ends when what was found changes or
  becomes more severe.
- **Messages count and do not name.** `baseline.new_findings` carries the host's
  name and how many critical and high findings are new or no longer accepted.

### Host data classes

ADR 0018 lists the reads there were when it was accepted. These came after it:

| Action | Class | Reason |
|---|---|---|
| `monitors.alert.list` | filtered | Alerts about monitors of hosts outside the grants or of no host, and about places outside the grants, are dropped. |
| `monitors.monitor.check` | none | It names monitors and not hosts, and `AnyHostScope` lets members call it. Its handler requires `operate` on the host of each monitor and answers about no other. |
| `monitors.monitor.events` | filtered | Reads one monitor; one of a host outside the grants or of no host is `not_found`. |
| `monitors.monitor.get` | filtered | Like `monitors.monitor.events`. Below admin the address is cut to its host and port, and the expected text is left out. |
| `monitors.monitor.history` | filtered | Like `monitors.monitor.events`. |
| `monitors.monitor.list` | filtered | Monitors of hosts outside the grants and of no host are dropped, and every number counts those that are left. |
| `monitors.monitor.test` | fleet | Asks any address from any host. |
| `monitors.suggestion.list` | fleet | Reads the proxies, tunnels and relays of the whole fleet. |
| `baseline.report.list` | filtered | Hosts outside the grants are dropped. |
| `baseline.report.get` | input (`/hostId`) | Reads the report of the one host it names. Below admin on that host, commands and the path of a program that a unit starts are left out. |
| `baseline.report.check` | input (`/hostId`) | Checks the one host it names; its handler requires `operate` there. |

## Alternatives considered

For the monitors:

- **The schedule on the agent.** Checks would go on while the controller is
  away, but nobody could be told of them. Every agent would need the
  definitions, a store for results and a way to bring both up to date.
- **One read for the schedule and for people.** Either every minute fills the
  journal, or a test leaves no trace.
- **A tick of one minute.** Three failed checks would take at least two
  minutes.
- **Counting how many monitors of a place fail at once.** A server with many
  sites that dies looks the same as a lost line.
- **Any answer since the first failure as the proof.** The line can go in
  between. In a simulation 27 of 300 short losses of a line then told a living
  target as down.
- **A fixed address outside that tells whether a place has a connection.**
  Darkpanel would send traffic that no admin asked for. Whoever wants that adds
  a ping monitor for a router or a name server.
- **Waiting for the time in the unit file.** The panel would stay away where no
  time server answers.

For the security check:

- **Judging on the agent.** Every new rule would wait for an update of every
  agent.
- **Rules as a data file.** 43 different conditions would need a language of
  their own.
- **A compliance scanner such as OpenSCAP.** Its hundreds of rules fail on
  healthy hosts that run Docker, and people stop reading.
- **A score.** Hosts are not comparable, and accepting findings would raise it.
- **Looking up versions in lists of known holes.** Debian and Ubuntu repair old
  versions, so healthy hosts would be accused.
- **Scanning ports from outside.** The firewall module's evaluator answers who
  gets in without any traffic.
- **Check now as a change, or as a read of the scope `operate`.** Both need the
  scope on every host, and other scope rules in core would have to hold for
  every action.
- **A method for resources on `ext.Dispatcher`.** Every module that fakes the
  dispatcher in its tests would have to grow with it.

## Consequences

For the monitors:

- A place can tell its own lost line from dead targets only when it checks two
  or more that it reaches in the same way. When all of these die together it
  takes that for a lost line.
- Where the certificate of an address with several servers behind it is renewed on
  one of them only, "was renewed" can be told once too early: nothing tells such
  an address from a single server before it goes back.
- While the controller is down nothing is checked and nobody is told. The user
  guide says how to watch the panel from outside.
- A host that checks monitors is not idle, and its agent may use more memory
  than one that checks none.
- Each reason why a check failed has a number that the stored results keep. A
  number is never changed or used again.
- An admin can ask any private address from any host. The threat model names
  what follows from that.

For the security check:

- A new rule needs no new agent unless it needs a fact that agents do not read
  yet. The check is unknown on a host until its agent is updated.
- Whoever changes what a check finds has to raise the number of the rule set and
  of that check. Otherwise every host sends a message about findings that are not
  new.
- A report is the host's own word. It helps against neglect, and not against
  somebody who is root on the host already.
- `controller.db` holds the weaknesses of every host in clear text. The file
  belongs to the controller's user alone, and its backups are sealed.
- Accepting a finding asks for no authenticator code, because it changes nothing
  on a host. An admin's API token can do it, and the audit log names the token.

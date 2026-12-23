# ADR 0022: Monitoring and audit

**Requirements:** none

## Status

Proposed

## Context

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

This record states what the security check adds to those decisions. The
monitors share it, and their decisions join it before it is accepted.

## Decision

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
  most 50 findings of a check, and recovers from a panic in one host's run. The
  commands it shows an admin come from fixed patterns. A name from the host
  stands in them in single quotes, and one with anything but printable ASCII
  gets no command.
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
  what was found and its severity, and ends when either is another.
- **Messages count and do not name.** `baseline.new_findings` carries the host's
  name and how many critical and high findings are new or no longer accepted.

### Host data classes

ADR 0018 lists the reads there were when it was accepted. These came after it:

| Action | Class | Reason |
|---|---|---|
| `baseline.report.list` | filtered | Hosts outside the grants are dropped. |
| `baseline.report.get` | input (`/hostId`) | Reads the report of the one host it names. Below admin on that host, commands and the path of a program that a unit starts are left out. |
| `baseline.report.check` | input (`/hostId`) | Checks the one host it names; its handler requires `operate` there. |

## Alternatives considered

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

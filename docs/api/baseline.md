# baseline API

Back to the [API reference](README.md).

## baseline.finding.accept v1

Accept a finding with a reason: it no longer counts as open until it changes, becomes more severe or its last day passes.

| Operation | Request |
|---|---|
| plan | `POST /api/v1/actions/baseline.finding.accept/v1/plan` |
| apply | `POST /api/v1/actions/baseline.finding.accept/v1/apply` |

Minimum scope: `admin`.

### Input

Sent in the `input` field of the request body.

| Field | Type | Required | Description |
|---|---|---|---|
| `check` | string | yes | The id of its check, such as ssh.password. |
| `fingerprint` | string | yes | The finding's fingerprint in the report. |
| `hostId` | string | yes | Id of the host. |
| `object` | string | no | What it is about, as the report names it, such as port:tcp/6379; left out for the host as a whole. |
| `reason` | string | yes | Why it is fine there. Everybody who may read the host can read it. |
| `severity` | string | yes | The finding's severity in the report. Values: critical, high, medium, low. |
| `until` | string | no | The last day it is accepted, such as 2027-01-31, in UTC: from tomorrow to five years ahead. Left out for no end. |

### Output

Returned in the `output` field of the change that apply returns.

| Field | Type | Required | Description |
|---|---|---|---|
| `acceptance` | object | yes |  |
| `acceptance.at` | string | yes |  |
| `acceptance.by` | string | yes | Who accepted the finding. |
| `acceptance.ended` | string | yes | Why it ended: the value changed, the finding became more severe, its last day passed or somebody withdrew it. Empty while it holds. Values: , changed, worse, expired, withdrawn. |
| `acceptance.endedAt` | string | yes |  |
| `acceptance.reason` | string | yes |  |
| `acceptance.until` | string | yes | Its last day in UTC, such as 2027-01-31; empty for no end. |
| `acceptance.value` | string | yes | The finding's value when it was accepted. |
| `check` | string | yes |  |
| `fingerprint` | string | yes |  |
| `hostId` | string | yes |  |
| `object` | string | yes |  |
| `severity` | string | yes | Values: critical, high, medium, low. |

## baseline.finding.reopen v1

Withdraw the acceptance of a finding, which counts as open again.

| Operation | Request |
|---|---|
| plan | `POST /api/v1/actions/baseline.finding.reopen/v1/plan` |
| apply | `POST /api/v1/actions/baseline.finding.reopen/v1/apply` |

Minimum scope: `admin`.

### Input

Sent in the `input` field of the request body.

| Field | Type | Required | Description |
|---|---|---|---|
| `check` | string | yes | The id of its check, such as ssh.password. |
| `hostId` | string | yes | Id of the host. |
| `object` | string | no | What it is about, as the report names it, such as port:tcp/6379; left out for the host as a whole. |

### Output

Returned in the `output` field of the change that apply returns.

| Field | Type | Required | Description |
|---|---|---|---|
| `acceptance` | object | yes |  |
| `acceptance.at` | string | yes |  |
| `acceptance.by` | string | yes | Who accepted the finding. |
| `acceptance.ended` | string | yes | Why it ended: the value changed, the finding became more severe, its last day passed or somebody withdrew it. Empty while it holds. Values: , changed, worse, expired, withdrawn. |
| `acceptance.endedAt` | string | yes |  |
| `acceptance.reason` | string | yes |  |
| `acceptance.until` | string | yes | Its last day in UTC, such as 2027-01-31; empty for no end. |
| `acceptance.value` | string | yes | The finding's value when it was accepted. |
| `check` | string | yes |  |
| `fingerprint` | string | yes |  |
| `hostId` | string | yes |  |
| `object` | string | yes |  |
| `severity` | string | yes | Values: critical, high, medium, low. |

## baseline.host.facts v1

Read what the security check judges: SSH, accounts, package sources, ports, containers, files that root runs and kernel settings. It writes nothing.

| Operation | Request |
|---|---|
| read | `POST /api/v1/hosts/{host}/actions/baseline.host.facts/v1/read` |

Minimum scope: `admin`.

### Input

Sent in the `input` field of the request body.

| Field | Type | Required | Description |
|---|---|---|---|
| `exposure` | boolean | no | Read who reaches the host's ports too, for a host whose firewall module does not answer. |
| `packages` | array of string | no | Packages to look for among the installed ones; a name may end in * for every name that starts so. |
| `sysctls` | array of string | no | Kernel keys to read, such as kernel.randomize_va_space; the * of net.ipv4.conf.*.rp_filter stands for all and for each interface with a default route. |

### Output

Returned in the `output` field of the response.

| Field | Type | Required | Description |
|---|---|---|---|
| `accounts` | array of object | yes | The host's accounts, by user id. |
| `accounts[].expired` | boolean | yes |  |
| `accounts[].groups` | array of string | yes | Its groups, the primary one among them. |
| `accounts[].login` | boolean | yes | It has a login shell. |
| `accounts[].name` | string | yes |  |
| `accounts[].password` | string | yes | none: the account opens without one; locked: no password opens it. Values: none, locked, set. |
| `accounts[].scheme` | string | yes | How a set password is stored: yescrypt, gost-yescrypt, scrypt, bcrypt, sha512, sha256, md5, des, nt or other. Empty without one. |
| `accounts[].uid` | integer | yes |  |
| `apt` | object or null | yes |  |
| `cut` | array of string | yes | The parts whose list reached its limit, so the rest of it is missing. |
| `docker` | object or null | yes |  |
| `exposure` | object or null | yes |  |
| `failed` | array of object | yes | The parts that could not be read. |
| `failed[].part` | string | yes |  |
| `failed[].partly` | boolean | no | What is there counts; the rest is missing. |
| `failed[].reason` | string | yes |  |
| `files` | array of object | yes | Of the files that root runs and the directories above them, those that somebody else owns or can change. |
| `files[].group` | string | yes | A group, or the group id when no group has it. |
| `files[].home` | boolean | no | It is, holds or lies in the home of an account with a login shell. |
| `files[].members` | array of string | yes | The accounts in the group, those whose primary group it is among them. |
| `files[].mode` | string | yes | Four octal digits, such as 0775. |
| `files[].owner` | string | yes | An account, or the user id when no account has it. |
| `files[].path` | string | yes |  |
| `files[].target` | string | no | Where it leads, for a link. |
| `files[].unit` | string | no | The systemd unit that starts it as root. |
| `kernel` | object or null | yes |  |
| `keys` | object or null | yes |  |
| `listeners` | array of object | yes | The sockets that wait for connections or datagrams. |
| `listeners[].addr` | string | yes |  |
| `listeners[].own` | boolean | yes | It is Darkpanel's. |
| `listeners[].port` | integer | yes |  |
| `listeners[].process` | string | yes | The programs that hold it, with a comma between them. |
| `listeners[].proto` | string | yes | Values: tcp, udp. |
| `listeners[].systemd` | boolean | yes | systemd holds it too: a socket unit opened it. |
| `os` | object or null | yes |  |
| `packages` | array of object | yes | The installed packages that were asked for. |
| `packages[].name` | string | yes |  |
| `packages[].version` | string | yes |  |
| `secrets` | array of object | yes | The files that hold password hashes, sudo's rules and SSH's host keys, with who can read or change them. |
| `secrets[].group` | string | yes | A group, or the group id when no group has it. |
| `secrets[].home` | boolean | no | It is, holds or lies in the home of an account with a login shell. |
| `secrets[].members` | array of string | yes | The accounts in the group, those whose primary group it is among them. |
| `secrets[].mode` | string | yes | Four octal digits, such as 0775. |
| `secrets[].owner` | string | yes | An account, or the user id when no account has it. |
| `secrets[].path` | string | yes |  |
| `secrets[].target` | string | no | Where it leads, for a link. |
| `secrets[].unit` | string | no | The systemd unit that starts it as root. |
| `setuid` | object or null | yes |  |
| `ssh` | object or null | yes |  |
| `sudo` | array of object | yes | The sudo rules that allow every command as root on this host, in sudo's order: the last one that names an account decides for it. |
| `sudo[].file` | string | yes |  |
| `sudo[].password` | boolean | yes | sudo asks for a password. |
| `sudo[].who` | array of string | yes | Whom it is for: accounts, %groups, #user ids or ALL. The last entry that fits an account decides; one with a ! in front leaves the account out of the rule. |
| `sysctls` | array of object | yes | The kernel keys that were asked for. |
| `sysctls[].interface` | string | yes | all or the interface that stands for the * of the key asked for; empty for a key without one. |
| `sysctls[].key` | string | yes | Such as kernel/randomize_va_space or net/ipv4/conf/eth0/rp_filter. |
| `sysctls[].value` | string or null | yes |  |

## baseline.report.check v1

Check a host now, which needs the operate scope on it. It answers at once; baseline.report.get says when the check is done.

| Operation | Request |
|---|---|
| read | `POST /api/v1/actions/baseline.report.check/v1/read` |

Minimum scope: `read`.

### Input

Sent in the `input` field of the request body.

| Field | Type | Required | Description |
|---|---|---|---|
| `hostId` | string | yes | Id of the host. |

### Output

Returned in the `output` field of the response.

| Field | Type | Required | Description |
|---|---|---|---|
| `state` | string | yes | started: the host is checked as soon as there is room; running: a check of it runs already; recent: one has just ended well. Values: started, running, recent. |

## baseline.report.get v1

Show the last security check of a host: each check with what was read, its findings and what to do.

| Operation | Request |
|---|---|
| read | `POST /api/v1/actions/baseline.report.get/v1/read` |

Minimum scope: `read`.

### Input

Sent in the `input` field of the request body.

| Field | Type | Required | Description |
|---|---|---|---|
| `hostId` | string | yes | Id of the host. |

### Output

Returned in the `output` field of the response.

| Field | Type | Required | Description |
|---|---|---|---|
| `checkedAt` | string | yes | When the last check that succeeded was made; empty before the first. |
| `checking` | string | yes | waiting: a check was asked for and waits for those of other hosts. Values: , waiting, running. |
| `checks` | array of object | yes |  |
| `checks[].expected` | string | yes |  |
| `checks[].findings` | array of object | yes | At most 50 that are open, and every one that is accepted, the most severe first. |
| `checks[].findings[].acceptance` | object or null | yes |  |
| `checks[].findings[].expected` | string | no | Given where it is not what the check expects. |
| `checks[].findings[].fingerprint` | string | yes | Stands for the value; baseline.finding.accept takes it. |
| `checks[].findings[].firstSeen` | string | yes |  |
| `checks[].findings[].object` | string | yes | What it is about, such as port:tcp/6379 or account:deploy; empty for the host as a whole. |
| `checks[].findings[].read` | string | yes | What was read. |
| `checks[].findings[].remedy` | object | yes |  |
| `checks[].findings[].remedy.cause` | string | yes | Which of the check's remedies it is. |
| `checks[].findings[].remedy.commands` | array of object | yes | For a root shell on the host. Empty for callers below admin. |
| `checks[].findings[].remedy.commands[].label` | string | yes | What it does. |
| `checks[].findings[].remedy.commands[].text` | string | yes |  |
| `checks[].findings[].remedy.page` | string | yes | The page that carries it out, below the host's address; empty for none. |
| `checks[].findings[].remedy.scope` | string | yes | The scope on the host that it needs. Values: operate, admin. |
| `checks[].findings[].remedy.text` | string | yes |  |
| `checks[].findings[].rises` | object or null | yes |  |
| `checks[].findings[].seenAt` | string | yes | When a check last saw it. |
| `checks[].findings[].severity` | string | yes | Values: critical, high, medium, low. |
| `checks[].findings[].title` | string | yes |  |
| `checks[].findings[].unconfirmed` | boolean | yes | The last check could not look again. |
| `checks[].findings[].value` | string | yes | What was found. An acceptance ends when it changes. |
| `checks[].group` | string | yes | Such as SSH or Accounts. |
| `checks[].id` | string | yes | Such as ssh.root-password. |
| `checks[].more` | object or null | yes |  |
| `checks[].outcome` | string | yes | Values: passed, finding, unknown, not_applicable. |
| `checks[].read` | string | yes | What was read. |
| `checks[].reason` | string | yes | Why it is unknown or does not apply. Beside findings, why there may be more. |
| `checks[].title` | string | yes |  |
| `checks[].why` | string | yes | Why it matters. |
| `counts` | object | yes |  |
| `counts.accepted` | integer | yes |  |
| `counts.critical` | integer | yes |  |
| `counts.high` | integer | yes |  |
| `counts.low` | integer | yes |  |
| `counts.medium` | integer | yes |  |
| `counts.notApplicable` | integer | yes |  |
| `counts.passed` | integer | yes |  |
| `counts.unknown` | integer | yes | Checks that could not be made, or only in part. They have not passed. |
| `failed` | object or null | yes |  |
| `hostId` | string | yes |  |
| `nextAt` | string | yes | When the next daily check is due; empty when none is. |
| `ruleSet` | integer | yes | The number of the rules the last check used; 0 before the first. |
| `state` | string | yes | never: not checked yet; failed: the first check failed; off: the module is turned off on the host; old_agent: its agent does not know the module; pending: not enrolled yet. A revoked host keeps its last report. Values: checked, never, failed, off, old_agent, pending, revoked. |

## baseline.report.list v1

List what the last security check of each host found, in numbers and with the worst finding.

| Operation | Request |
|---|---|
| read | `POST /api/v1/actions/baseline.report.list/v1/read` |

Minimum scope: `read`.

### Input

Sent in the `input` field of the request body.

This action takes no input fields.

### Output

Returned in the `output` field of the response.

| Field | Type | Required | Description |
|---|---|---|---|
| `hosts` | array of object | yes | Every host the caller may read, by name. |
| `hosts[].checkedAt` | string | yes |  |
| `hosts[].checking` | string | yes | Values: , waiting, running. |
| `hosts[].counts` | object | yes | Of the last report of a host in the state checked; zero in any other. |
| `hosts[].counts.accepted` | integer | yes |  |
| `hosts[].counts.critical` | integer | yes |  |
| `hosts[].counts.high` | integer | yes |  |
| `hosts[].counts.low` | integer | yes |  |
| `hosts[].counts.medium` | integer | yes |  |
| `hosts[].counts.notApplicable` | integer | yes |  |
| `hosts[].counts.passed` | integer | yes |  |
| `hosts[].counts.unknown` | integer | yes | Checks that could not be made, or only in part. They have not passed. |
| `hosts[].failed` | object or null | yes |  |
| `hosts[].hostId` | string | yes |  |
| `hosts[].hostName` | string | yes |  |
| `hosts[].lastSeenAt` | string | yes | When the host was last seen; empty when it never was. |
| `hosts[].state` | string | yes | As in baseline.report.get. Values: checked, never, failed, off, old_agent, pending, revoked. |
| `hosts[].worst` | object or null | yes |  |

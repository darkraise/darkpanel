# monitors API

Back to the [API reference](README.md).

## monitors.alert.list v1

List the firing alerts of the monitors and of the hosts that check them, and those resolved in the last 24 hours.

| Operation | Request |
|---|---|
| read | `POST /api/v1/actions/monitors.alert.list/v1/read` |

Minimum scope: `read`.

### Input

Sent in the `input` field of the request body.

This action takes no input fields.

### Output

Returned in the `output` field of the response.

| Field | Type | Required | Description |
|---|---|---|---|
| `alerts` | array of object | yes | The firing alerts, then those resolved in the last 24 hours, each the newest first: of monitors the caller may read, and of hosts that check. |
| `alerts[].detail` | string | yes | In at most 90 characters: why it fires, or how long it lasted once it is resolved. For a certificate it is when that ends, the new one's once it is resolved. |
| `alerts[].hostId` | string | yes | The host the monitor belongs to, or the one that checks; empty for a monitor of no host, and for the monitors that no host checks. |
| `alerts[].hostName` | string | yes |  |
| `alerts[].kind` | string | yes | down and certificate are about a monitor. cut_off, for a host that reaches none of its targets, and no_result, for monitors without a result for 10 minutes, are about a host that checks. Values: down, certificate, cut_off, no_result. |
| `alerts[].monitorId` | string | yes | Empty for an alert about a host that checks. |
| `alerts[].monitors` | integer | yes | 1 for an alert about a monitor; for one about a host, how many monitors that host checks, and for the one about monitors without such a host, how many these are, as far as the caller may read them. |
| `alerts[].severity` | string | yes | Values: warning, critical. |
| `alerts[].since` | string (date-time) | yes | When it fired, or when it was resolved. |
| `alerts[].state` | string | yes | Values: firing, resolved. |
| `alerts[].title` | string | yes | Such as: shop is down. |

## monitors.monitor.check v1

Check monitors now and wait for the results. It needs operate on the host each monitor belongs to, or on the whole fleet for one of no host.

| Operation | Request |
|---|---|
| read | `POST /api/v1/actions/monitors.monitor.check/v1/read` |

Minimum scope: `operate`.

### Input

Sent in the `input` field of the request body.

| Field | Type | Required | Description |
|---|---|---|---|
| `ids` | array of string | yes | The ids of 1 to 50 monitors, none of them paused. |

### Output

Returned in the `output` field of the response.

| Field | Type | Required | Description |
|---|---|---|---|
| `results` | array of object | yes | One for each id, in order, but none for a monitor that was deleted meanwhile. |
| `results[].id` | string | yes |  |
| `results[].monitor` | object | yes | The monitor afterwards. |
| `results[].monitor.address` | string | yes | The target; a URL is cut to its scheme, host and port below admin. |
| `results[].monitor.certificate` | object or null | yes |  |
| `results[].monitor.createdAt` | string (date-time) | yes |  |
| `results[].monitor.detail` | string | yes | Why it is in that state, in words; empty when it is up or paused. |
| `results[].monitor.finalHost` | string | yes | http: the host the last redirect led to, when it is not the target's. |
| `results[].monitor.hostId` | string | yes | The host it belongs to; empty for none. |
| `results[].monitor.hostName` | string | yes |  |
| `results[].monitor.id` | string | yes |  |
| `results[].monitor.intervalSeconds` | integer | yes |  |
| `results[].monitor.kind` | string | yes | http watches a website, tcp a port, tls a certificate, ping a machine. Values: http, tcp, tls, ping. |
| `results[].monitor.last` | object or null | yes |  |
| `results[].monitor.mayCheck` | boolean | yes | Whether the caller may check it now with monitors.monitor.check. |
| `results[].monitor.measured30` | number or null | yes |  |
| `results[].monitor.name` | string | yes |  |
| `results[].monitor.pausedUntil` | string (date-time) or null | yes |  |
| `results[].monitor.placeGone` | boolean | yes | Whether the host that checked it was deleted, so nothing is measured until another one is chosen. |
| `results[].monitor.placeId` | string | yes | The host that checks it; empty when the caller may not see that host, and when it was deleted. |
| `results[].monitor.placeName` | string | yes |  |
| `results[].monitor.run` | object or null | yes |  |
| `results[].monitor.severity` | string | yes | Of its alerts. Values: warning, critical. |
| `results[].monitor.since` | string (date-time) | yes | When the state began. |
| `results[].monitor.state` | string | yes | waiting: since it was added, resumed or changed it has neither passed a check nor failed often enough to be down. unmeasured: nothing is known at the moment, which says nothing about the target. Values: waiting, up, down, unmeasured, paused. |
| `results[].monitor.uptime30` | number or null | yes |  |
| `results[].problem` | string | yes | Why it was not checked, in words; empty when it was, whether the check passed or failed. |

## monitors.monitor.create v1

Add a monitor: a website, a port, a certificate or a machine that one host of the fleet checks.

| Operation | Request |
|---|---|
| plan | `POST /api/v1/actions/monitors.monitor.create/v1/plan` |
| apply | `POST /api/v1/actions/monitors.monitor.create/v1/apply` |

Minimum scope: `admin`.

### Input

Sent in the `input` field of the request body.

| Field | Type | Required | Description |
|---|---|---|---|
| `acceptUntrusted` | boolean | no | http and tls: accept a certificate that is not valid, such as a self-signed one. Anybody in between could then answer for the target; the end of the certificate is still watched. |
| `certDays` | integer | no | http and tls: how many days before the end of the certificate the warning comes: 1 to 90; when left out, 15 % of the certificate's lifetime, but 21 days at most. |
| `downAfter` | integer | no | How many failed checks in a row make it down: 1 to 10; 3 when left out. |
| `expectStatus` | string | no | http: the accepted codes and ranges, at most 10, such as 200-299,401; 200-299 when left out. |
| `expectText` | string | no | http: a text of at most 200 bytes that the first 1 MiB of the answer must hold. |
| `hostId` | string | no | The host it belongs to, whose members see it and whose groups' channels get its alerts; none when left out. |
| `intervalSeconds` | integer | no | How often it is checked: 30 to 3600; 60 when left out. |
| `kind` | string | yes | http watches a website, tcp a port, tls a certificate, ping a machine. A monitor keeps its kind. Values: http, tcp, tls, ping. |
| `name` | string | yes | 1 to 64 letters, digits, spaces, dots, underscores or hyphens, starting with a letter or digit; unique without regard to case. |
| `noRedirects` | boolean | no | http: take a redirect as the answer instead of following it. |
| `placeId` | string | no | The host that checks it: an enrolled one with the monitors module on; the controller's own when left out. |
| `serverName` | string | no | tls: the name to ask for and to verify, when it is not the target's host. |
| `severity` | string | no | Of its alerts; critical when left out. Values: warning, critical. |
| `target` | string | yes | http: an http or https URL without a user name and without a fragment. tcp and tls: host:port. ping: a host. A host is a name or an IP address; link-local, multicast and cloud metadata addresses are refused. At most 2048 printable ASCII characters. The change record keeps it, so name no address that holds a token. |
| `timeoutSeconds` | integer | no | 1 to 30, and shorter than the interval; 10 when left out. |
| `upAfter` | integer | no | How many passed checks in a row make it up again: 1 to 5; 2 when left out. |

### Output

Returned in the `output` field of the change that apply returns.

| Field | Type | Required | Description |
|---|---|---|---|
| `id` | string | yes | The monitor's id. |
| `name` | string | yes | The monitor's name. |

## monitors.monitor.delete v1

Delete a monitor with its history; the confirmation phrase is its name.

| Operation | Request |
|---|---|
| plan | `POST /api/v1/actions/monitors.monitor.delete/v1/plan` |
| apply | `POST /api/v1/actions/monitors.monitor.delete/v1/apply` |

Minimum scope: `admin`.

### Input

Sent in the `input` field of the request body.

| Field | Type | Required | Description |
|---|---|---|---|
| `id` | string | yes | The monitor's id. |

### Output

Returned in the `output` field of the change that apply returns.

| Field | Type | Required | Description |
|---|---|---|---|
| `id` | string | yes | The monitor's id. |
| `name` | string | yes | The monitor's name. |

## monitors.monitor.events v1

List the state changes of a monitor, the newest first.

| Operation | Request |
|---|---|
| read | `POST /api/v1/actions/monitors.monitor.events/v1/read` |

Minimum scope: `read`.

### Input

Sent in the `input` field of the request body.

| Field | Type | Required | Description |
|---|---|---|---|
| `before` | string (date-time) | no | Only events before this time, such as the next of the page before; the newest when left out. |
| `id` | string | yes | The monitor's id. |

### Output

Returned in the `output` field of the response.

| Field | Type | Required | Description |
|---|---|---|---|
| `events` | array of object | yes | At most 50, the newest first. |
| `events[].at` | string (date-time) | yes |  |
| `events[].detail` | string | yes | Why, in words; empty for up, paused and waiting. |
| `events[].seconds` | integer | yes | How long it lasted, or has lasted so far. |
| `events[].state` | string | yes | The state that began. Values: waiting, up, down, unmeasured, paused. |
| `next` | string (date-time) or null | yes |  |

## monitors.monitor.get v1

Show one monitor with its settings, its uptime and its days.

| Operation | Request |
|---|---|
| read | `POST /api/v1/actions/monitors.monitor.get/v1/read` |

Minimum scope: `read`.

### Input

Sent in the `input` field of the request body.

| Field | Type | Required | Description |
|---|---|---|---|
| `id` | string | yes | The monitor's id. |

### Output

Returned in the `output` field of the response.

| Field | Type | Required | Description |
|---|---|---|---|
| `days` | array of object | yes | The last 90 days in UTC, today included, the oldest first, from its creation on. |
| `days[].day` | string | yes | The date in UTC, such as 2026-12-22. |
| `days[].down` | integer | yes |  |
| `days[].paused` | integer | yes |  |
| `days[].unmeasured` | integer | yes |  |
| `days[].up` | integer | yes |  |
| `definition` | object | yes | Its settings, defaults included. Below admin the target is cut as address is, and the expected text is left out. |
| `definition.acceptUntrusted` | boolean | no | http and tls: accept a certificate that is not valid, such as a self-signed one. Anybody in between could then answer for the target; the end of the certificate is still watched. |
| `definition.certDays` | integer | no | http and tls: how many days before the end of the certificate the warning comes: 1 to 90; when left out, 15 % of the certificate's lifetime, but 21 days at most. |
| `definition.downAfter` | integer | no | How many failed checks in a row make it down: 1 to 10; 3 when left out. |
| `definition.expectStatus` | string | no | http: the accepted codes and ranges, at most 10, such as 200-299,401; 200-299 when left out. |
| `definition.expectText` | string | no | http: a text of at most 200 bytes that the first 1 MiB of the answer must hold. |
| `definition.hostId` | string | no | The host it belongs to, whose members see it and whose groups' channels get its alerts; none when left out. |
| `definition.intervalSeconds` | integer | no | How often it is checked: 30 to 3600; 60 when left out. |
| `definition.kind` | string | yes | http watches a website, tcp a port, tls a certificate, ping a machine. A monitor keeps its kind. Values: http, tcp, tls, ping. |
| `definition.name` | string | yes | 1 to 64 letters, digits, spaces, dots, underscores or hyphens, starting with a letter or digit; unique without regard to case. |
| `definition.noRedirects` | boolean | no | http: take a redirect as the answer instead of following it. |
| `definition.placeId` | string | no | The host that checks it: an enrolled one with the monitors module on; the controller's own when left out. |
| `definition.serverName` | string | no | tls: the name to ask for and to verify, when it is not the target's host. |
| `definition.severity` | string | no | Of its alerts; critical when left out. Values: warning, critical. |
| `definition.target` | string | yes | http: an http or https URL without a user name and without a fragment. tcp and tls: host:port. ping: a host. A host is a name or an IP address; link-local, multicast and cloud metadata addresses are refused. At most 2048 printable ASCII characters. The change record keeps it, so name no address that holds a token. |
| `definition.timeoutSeconds` | integer | no | 1 to 30, and shorter than the interval; 10 when left out. |
| `definition.upAfter` | integer | no | How many passed checks in a row make it up again: 1 to 5; 2 when left out. |
| `monitor` | object | yes |  |
| `monitor.address` | string | yes | The target; a URL is cut to its scheme, host and port below admin. |
| `monitor.certificate` | object or null | yes |  |
| `monitor.createdAt` | string (date-time) | yes |  |
| `monitor.detail` | string | yes | Why it is in that state, in words; empty when it is up or paused. |
| `monitor.finalHost` | string | yes | http: the host the last redirect led to, when it is not the target's. |
| `monitor.hostId` | string | yes | The host it belongs to; empty for none. |
| `monitor.hostName` | string | yes |  |
| `monitor.id` | string | yes |  |
| `monitor.intervalSeconds` | integer | yes |  |
| `monitor.kind` | string | yes | http watches a website, tcp a port, tls a certificate, ping a machine. Values: http, tcp, tls, ping. |
| `monitor.last` | object or null | yes |  |
| `monitor.mayCheck` | boolean | yes | Whether the caller may check it now with monitors.monitor.check. |
| `monitor.measured30` | number or null | yes |  |
| `monitor.name` | string | yes |  |
| `monitor.pausedUntil` | string (date-time) or null | yes |  |
| `monitor.placeGone` | boolean | yes | Whether the host that checked it was deleted, so nothing is measured until another one is chosen. |
| `monitor.placeId` | string | yes | The host that checks it; empty when the caller may not see that host, and when it was deleted. |
| `monitor.placeName` | string | yes |  |
| `monitor.run` | object or null | yes |  |
| `monitor.severity` | string | yes | Of its alerts. Values: warning, critical. |
| `monitor.since` | string (date-time) | yes | When the state began. |
| `monitor.state` | string | yes | waiting: since it was added, resumed or changed it has neither passed a check nor failed often enough to be down. unmeasured: nothing is known at the moment, which says nothing about the target. Values: waiting, up, down, unmeasured, paused. |
| `monitor.uptime30` | number or null | yes |  |
| `uptime` | array of object | yes | For the last 24 hours, and for the last 7, 30 and 90 days in UTC, today included. |
| `uptime[].downSeconds` | integer | yes |  |
| `uptime[].measuredPercent` | number or null | yes |  |
| `uptime[].percent` | number or null | yes |  |
| `uptime[].range` | string | yes | Values: 24h, 7d, 30d, 90d. |

## monitors.monitor.history v1

Show how fast a monitor's target answered over a time range.

| Operation | Request |
|---|---|
| read | `POST /api/v1/actions/monitors.monitor.history/v1/read` |

Minimum scope: `read`.

### Input

Sent in the `input` field of the request body.

| Field | Type | Required | Description |
|---|---|---|---|
| `id` | string | yes | The monitor's id. |
| `range` | string | yes | How far back from now. Values: 24h, 7d, 30d, 90d. |

### Output

Returned in the `output` field of the response.

| Field | Type | Required | Description |
|---|---|---|---|
| `points` | array of object | yes | One for each step of the range, the oldest first, at most 720. |
| `points[].at` | string (date-time) | yes | When the step begins. |
| `points[].avgMs` | integer or null | yes |  |
| `points[].checks` | integer | yes | How many checks brought a result. |
| `points[].failed` | integer | yes | How many of them failed. |
| `points[].maxMs` | integer or null | yes |  |
| `stepSeconds` | integer | yes | The length of a point's step, at least two intervals of the monitor. |

## monitors.monitor.list v1

List the monitors with their states, and the hosts that check them.

| Operation | Request |
|---|---|
| read | `POST /api/v1/actions/monitors.monitor.list/v1/read` |

Minimum scope: `read`.

### Input

Sent in the `input` field of the request body.

This action takes no input fields.

### Output

Returned in the `output` field of the response.

| Field | Type | Required | Description |
|---|---|---|---|
| `monitors` | array of object | yes | By name: those of the hosts the caller may read, and those of no host for a caller with access to the whole fleet. |
| `monitors[].address` | string | yes | The target; a URL is cut to its scheme, host and port below admin. |
| `monitors[].certificate` | object or null | yes |  |
| `monitors[].createdAt` | string (date-time) | yes |  |
| `monitors[].detail` | string | yes | Why it is in that state, in words; empty when it is up or paused. |
| `monitors[].finalHost` | string | yes | http: the host the last redirect led to, when it is not the target's. |
| `monitors[].hostId` | string | yes | The host it belongs to; empty for none. |
| `monitors[].hostName` | string | yes |  |
| `monitors[].id` | string | yes |  |
| `monitors[].intervalSeconds` | integer | yes |  |
| `monitors[].kind` | string | yes | http watches a website, tcp a port, tls a certificate, ping a machine. Values: http, tcp, tls, ping. |
| `monitors[].last` | object or null | yes |  |
| `monitors[].mayCheck` | boolean | yes | Whether the caller may check it now with monitors.monitor.check. |
| `monitors[].measured30` | number or null | yes |  |
| `monitors[].name` | string | yes |  |
| `monitors[].pausedUntil` | string (date-time) or null | yes |  |
| `monitors[].placeGone` | boolean | yes | Whether the host that checked it was deleted, so nothing is measured until another one is chosen. |
| `monitors[].placeId` | string | yes | The host that checks it; empty when the caller may not see that host, and when it was deleted. |
| `monitors[].placeName` | string | yes |  |
| `monitors[].run` | object or null | yes |  |
| `monitors[].severity` | string | yes | Of its alerts. Values: warning, critical. |
| `monitors[].since` | string (date-time) | yes | When the state began. |
| `monitors[].state` | string | yes | waiting: since it was added, resumed or changed it has neither passed a check nor failed often enough to be down. unmeasured: nothing is known at the moment, which says nothing about the target. Values: waiting, up, down, unmeasured, paused. |
| `monitors[].uptime30` | number or null | yes |  |
| `places` | array of object | yes | The hosts that check these monitors, by name, without those the caller may not read. |
| `places[].detail` | string | yes | The problem in words. |
| `places[].id` | string | yes |  |
| `places[].monitors` | integer | yes | How many of the monitors in this answer it checks. |
| `places[].name` | string | yes |  |
| `places[].problem` | string | yes | What keeps it from checking: place_offline \| place_revoked \| module_off \| agent_old \| agent_new \| place_failed, or what it is cut off from: cut_all \| cut_public \| cut_tailnet \| cut_names \| cut_public_names \| cut_tailnet_names, or of one address family only: cut_all_ipv4 \| cut_all_ipv6 \| cut_public_ipv4 \| cut_public_ipv6; empty for nothing. |
| `places[].since` | string (date-time) or null | yes |  |
| `places[].unmeasured` | integer | yes | How many of these are not measured. |
| `running` | boolean | yes | Whether the controller runs checks. It does not while a restored backup waits for its release, nor right after a start until its clock can be trusted. |
| `untold` | integer or null | yes |  |
| `unwarned` | integer or null | yes |  |

## monitors.monitor.pause v1

Pause monitors: no checks and no alerts until they are resumed or the pause ends by itself.

| Operation | Request |
|---|---|
| plan | `POST /api/v1/actions/monitors.monitor.pause/v1/plan` |
| apply | `POST /api/v1/actions/monitors.monitor.pause/v1/apply` |

Minimum scope: `admin`.

### Input

Sent in the `input` field of the request body.

| Field | Type | Required | Description |
|---|---|---|---|
| `ids` | array of string | yes | The ids of 1 to 200 monitors. |
| `minutes` | integer | no | After how many minutes the pause ends by itself: 5 to 10080; never when left out. |

### Output

Returned in the `output` field of the change that apply returns.

| Field | Type | Required | Description |
|---|---|---|---|
| `monitors` | array of object | yes | The monitors the change was about. |
| `monitors[].id` | string | yes | The monitor's id. |
| `monitors[].name` | string | yes | The monitor's name. |

## monitors.monitor.resume v1

Check paused monitors again.

| Operation | Request |
|---|---|
| plan | `POST /api/v1/actions/monitors.monitor.resume/v1/plan` |
| apply | `POST /api/v1/actions/monitors.monitor.resume/v1/apply` |

Minimum scope: `admin`.

### Input

Sent in the `input` field of the request body.

| Field | Type | Required | Description |
|---|---|---|---|
| `ids` | array of string | yes | The ids of 1 to 200 monitors; one that is not paused stays as it is. |

### Output

Returned in the `output` field of the change that apply returns.

| Field | Type | Required | Description |
|---|---|---|---|
| `monitors` | array of object | yes | The monitors the change was about. |
| `monitors[].id` | string | yes | The monitor's id. |
| `monitors[].name` | string | yes | The monitor's name. |

## monitors.monitor.test v1

Take checks from a host once, without a monitor. Nothing is stored but an audit entry with the caller and the targets, without paths and queries.

| Operation | Request |
|---|---|
| read | `POST /api/v1/actions/monitors.monitor.test/v1/read` |

Minimum scope: `admin`.

### Input

Sent in the `input` field of the request body.

| Field | Type | Required | Description |
|---|---|---|---|
| `checks` | array of object | yes | 1 to 100. |
| `checks[].acceptUntrusted` | boolean | no | http and tls: a certificate that is not valid is reported and does not fail the check. |
| `checks[].expectStatus` | string | no | http: the accepted codes and ranges, such as 200-299,401; empty for 200-299. |
| `checks[].expectText` | string | no | http: a text the first 1 MiB of the answer must hold. |
| `checks[].id` | string | yes | Names the check in the answer; each id stands once in a batch. |
| `checks[].kind` | string | yes | http \| tcp \| tls \| ping. |
| `checks[].noRedirects` | boolean | no | http: take a redirect as the answer instead of following it. |
| `checks[].serverName` | string | no | tls: the name to ask for and to verify, when it is not the target's host. |
| `checks[].target` | string | yes | A URL for http, host:port for tcp and tls, a host for ping. |
| `checks[].timeoutSeconds` | integer | yes | 1 to 30. |
| `placeId` | string | no | The host to check from; the controller's own when left out. |

### Output

Returned in the `output` field of the response.

| Field | Type | Required | Description |
|---|---|---|---|
| `problem` | string | yes | Why nothing was checked, in words; empty when the host checked. |
| `results` | array of object | yes | One for each check, in order; empty with a problem. |
| `results[].certificateEnds` | string (date-time) or null | yes |  |
| `results[].detail` | string | yes | Why it did not pass, in words; empty when it did. |
| `results[].id` | string | yes | The check's. |
| `results[].ms` | integer | yes | How long the answer took, in milliseconds. |
| `results[].passed` | boolean | yes |  |
| `results[].status` | integer | yes | http: the code of the answer; 0 without one. |

## monitors.monitor.update v1

Give a monitor a new definition; a setting that is left out goes back to its default.

| Operation | Request |
|---|---|
| plan | `POST /api/v1/actions/monitors.monitor.update/v1/plan` |
| apply | `POST /api/v1/actions/monitors.monitor.update/v1/apply` |

Minimum scope: `admin`.

### Input

Sent in the `input` field of the request body.

| Field | Type | Required | Description |
|---|---|---|---|
| `acceptUntrusted` | boolean | no | http and tls: accept a certificate that is not valid, such as a self-signed one. Anybody in between could then answer for the target; the end of the certificate is still watched. |
| `certDays` | integer | no | http and tls: how many days before the end of the certificate the warning comes: 1 to 90; when left out, 15 % of the certificate's lifetime, but 21 days at most. |
| `downAfter` | integer | no | How many failed checks in a row make it down: 1 to 10; 3 when left out. |
| `expectStatus` | string | no | http: the accepted codes and ranges, at most 10, such as 200-299,401; 200-299 when left out. |
| `expectText` | string | no | http: a text of at most 200 bytes that the first 1 MiB of the answer must hold. |
| `hostId` | string | no | The host it belongs to, whose members see it and whose groups' channels get its alerts; none when left out. |
| `id` | string | yes | The monitor's id. |
| `intervalSeconds` | integer | no | How often it is checked: 30 to 3600; 60 when left out. |
| `kind` | string | yes | http watches a website, tcp a port, tls a certificate, ping a machine. A monitor keeps its kind. Values: http, tcp, tls, ping. |
| `name` | string | yes | 1 to 64 letters, digits, spaces, dots, underscores or hyphens, starting with a letter or digit; unique without regard to case. |
| `noRedirects` | boolean | no | http: take a redirect as the answer instead of following it. |
| `placeId` | string | no | The host that checks it: an enrolled one with the monitors module on; the controller's own when left out. |
| `serverName` | string | no | tls: the name to ask for and to verify, when it is not the target's host. |
| `severity` | string | no | Of its alerts; critical when left out. Values: warning, critical. |
| `target` | string | yes | http: an http or https URL without a user name and without a fragment. tcp and tls: host:port. ping: a host. A host is a name or an IP address; link-local, multicast and cloud metadata addresses are refused. At most 2048 printable ASCII characters. The change record keeps it, so name no address that holds a token. |
| `timeoutSeconds` | integer | no | 1 to 30, and shorter than the interval; 10 when left out. |
| `upAfter` | integer | no | How many passed checks in a row make it up again: 1 to 5; 2 when left out. |

### Output

Returned in the `output` field of the change that apply returns.

| Field | Type | Required | Description |
|---|---|---|---|
| `id` | string | yes | The monitor's id. |
| `name` | string | yes | The monitor's name. |

## monitors.suggestion.add v1

Add several websites as monitors at once, such as the names monitors.suggestion.list offers.

| Operation | Request |
|---|---|
| plan | `POST /api/v1/actions/monitors.suggestion.add/v1/plan` |
| apply | `POST /api/v1/actions/monitors.suggestion.add/v1/apply` |

Minimum scope: `admin`.

### Input

Sent in the `input` field of the request body.

| Field | Type | Required | Description |
|---|---|---|---|
| `monitors` | array of object | yes | 1 to 100 websites. Settings not named here have their defaults. |
| `monitors[].acceptUntrusted` | boolean | no | Accept a certificate that is not valid. |
| `monitors[].expectStatus` | string | no | The accepted codes and ranges, such as 200-299,401; 200-299 when left out. |
| `monitors[].hostId` | string | no | The host it belongs to; none when left out. |
| `monitors[].name` | string | yes | As monitors.monitor.create takes it. |
| `monitors[].target` | string | yes | An http or https URL, as monitors.monitor.create takes it. |
| `placeId` | string | no | The host that checks them, as monitors.monitor.create takes it. |

### Output

Returned in the `output` field of the change that apply returns.

| Field | Type | Required | Description |
|---|---|---|---|
| `monitors` | array of object | yes | The monitors the change was about. |
| `monitors[].id` | string | yes | The monitor's id. |
| `monitors[].name` | string | yes | The monitor's name. |

## monitors.suggestion.list v1

List the websites Darkpanel knows and no monitor watches: proxy hosts, tunnel hostnames, DERP and Headscale servers and the panel itself.

| Operation | Request |
|---|---|
| read | `POST /api/v1/actions/monitors.suggestion.list/v1/read` |

Minimum scope: `admin`.

### Input

Sent in the `input` field of the request body.

This action takes no input fields.

### Output

Returned in the `output` field of the response.

| Field | Type | Required | Description |
|---|---|---|---|
| `monitored` | integer | yes | How many names are left out because an http monitor watches them already. |
| `suggestions` | array of object | yes | By name. |
| `suggestions[].acceptUntrusted` | boolean | yes | Whether its certificate is self-signed on purpose. |
| `suggestions[].expectStatus` | string | yes | The accepted codes and ranges; empty for the default. Behind an access list they include 401 and 403, which the proxy answers without asking the site: such a monitor tells whether the proxy works, and nothing about the site. |
| `suggestions[].hostId` | string | yes | The host it belongs to; empty when that is none or not certain. |
| `suggestions[].hostName` | string | yes |  |
| `suggestions[].name` | string | yes | A free name for the monitor. |
| `suggestions[].sources` | array of string | yes | Where Darkpanel knows it from, in words, such as: Nginx Proxy Manager on web-1. |
| `suggestions[].target` | string | yes | The URL to check. |
| `turnedOff` | integer | yes | How many proxy hosts are left out because they are turned off. |
| `unlisted` | array of string | yes | Where Darkpanel knows more names than the 300 of one answer, in words as sources has them. They follow once some of these are monitored. |
| `unreadable` | array of string | yes | The names of the hosts that did not answer in time, so their names are missing. |

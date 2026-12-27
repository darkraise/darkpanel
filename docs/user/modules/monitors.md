# Monitors

## Overview

The `monitors` module watches websites, ports, certificates and machines. A
monitor names one target and one host of the fleet, its **place**, which checks
the target every minute, or at the interval you choose. The controller keeps
the monitors, their states and their history; the place only takes the checks
and keeps nothing.

| Kind | What a check does | It passes when |
|---|---|---|
| `http` | Sends a `GET` over HTTP/1.1 and follows up to 5 redirects. | The last answer has an accepted status and, if you ask for one, holds a text. Over `https` the certificate has to be valid too. |
| `tcp` | Opens a connection and closes it. | The connection opens. |
| `tls` | Opens a connection that starts with TLS, as on port 443, 465, 993 or 995, and reads the certificate. | The certificate is valid for the name. |
| `ping` | Sends up to 3 echo requests, one second apart. | One of them is answered. |

A monitor is in one of five states:

| State | Meaning |
|---|---|
| `waiting` | Since it was added, resumed or changed it has neither passed a check nor failed often enough to be `down`. |
| `up` | It passed, and has not failed often enough in a row since to be `down`. |
| `down` | Three checks in a row failed, or as many as you set. After two that pass, or as many as you set, it is up again. |
| `unmeasured` | Nothing is known at the moment. That says nothing about the target. |
| `paused` | An admin paused it: no checks and no alerts. |

While its checks speak for another state than the one it is in, a monitor is
checked every 20 seconds instead of at its interval, so three failed checks take
40 seconds. In the two minutes after a start of the controller no monitor goes
down, because hosts and networks come back first.

A monitor is `unmeasured` when its last result is older than its interval and 2
minutes: its place is offline or cannot check, or the controller was not running.
It is also `unmeasured` while its place is cut off from it. The detail says
which. That neither ends an outage nor begins one.

### Dead target or lost connection

When a target does not answer, it can be dead, or its place can have lost its
own connection. So before a monitor goes `down` for that reason, the place also
checks others that it reaches in the same way: on the internet, on its tailnet,
or anywhere for a private address. IPv4 and IPv6 are two ways, because a place can
lose one of them alone, but not on a tailnet. The names it looks up are compared
likewise.

- When one of them answers at the same moment, the target is `down`.
- When none of them answers any more, the place is **cut off**. Its monitors are
  `unmeasured`, one alert names the place, and a few monitors are tried every
  20 seconds until one answers. A place has one such alert at a time: when it
  loses its tailnet first and the internet later, the second loss sends no
  further message, and the monitors behind it read **Not measured** too. Only a
  place that has lost IPv4 or IPv6 alone is told again when it loses the other
  one as well.
- When there is no other that can tell, the monitor goes `down`, and its message
  says that the connection of the place can be the cause too.

A failure that the target itself gives, such as an error page or an expired
certificate, needs no comparison. Let each place check at least two targets at
different addresses, two with IPv6 as well when it checks any that have nothing
else, and names under two domains. Some cases stay undecided:

- Two targets that die together look like a lost connection when nothing else
  the place reaches in the same way answers.
- When the name server of a place fails, names that are still in a cache answer,
  and the others can count as `down`.
- A lost tunnel to a private network, such as a WireGuard one, looks like dead
  machines while any other private or public target answers.
- A router whose line is down may answer every `http` address with a page of its
  own. Set `expectText`, or use `https`.
- A line that drops for a few seconds again and again, or a target that fails
  now and then, can count as `down`. Raise `downAfter` for it.

### Certificates

A monitor of an `https` address or of the kind `tls` judges the certificate at
each check: its dates, its name, and whether the place trusts who issued it.
When it is not valid the monitor goes `down`, because browsers refuse such a
site too, and the check ends before it asks for the page.

- **Self-signed ones.** Make the place trust your own authority with
  `update-ca-certificates`, which counts from the next check on. Or set
  `acceptUntrusted` for a service inside your network. The check then passes
  with any certificate and still watches its end, but anybody in between could
  answer for the service.
- **Several servers behind one name.** A check reaches one of them, and the
  certificate that ends first counts, of those that the addresses of the name
  have shown lately. So the alert stays while only one of two servers has the new
  one. An address has the new one once it shows it in two checks in a row. If it
  goes back to the old one, there are several servers behind it, as with a load
  balancer. Then, and at an address that no check reaches any more, the old one
  counts until 60 checks and an hour have not seen it. To forget it at once,
  pause the monitor and resume it.
- **Ended ones.** That a certificate has ended is told once, when a check has seen
  it. With several servers the others may still answer, so the monitor can stay
  `up`, or go `down` and `up` again. That is not told each time.
- **Redirects.** The certificate of a host that a redirect leads to has to be
  valid too, but its end is not watched. Add a monitor for that host.
- **Revoked ones.** Nobody is asked whether a certificate was revoked.

### Alerts and messages

| Alert | When | Severity |
|---|---|---|
| "shop is down" | From the moment a monitor is `down` until it is `up`. When the certificate is why, the title says so; when it is because it has ended, the next alert tells it instead. | The monitor's; a warning when only the intermediate certificate is missing |
| "The certificate of shop ends in 13 days" | From its warning until it is renewed, with a second message for the last step: 7 days before the end, or 5 % of the lifetime when that is shorter. A third message says that it has ended. | A warning, then the monitor's |
| "web-1 reaches no address on the internet", and others like it | While the place is cut off. | Critical when one of the monitors behind it is |
| "Monitors checked from web-1 get no result" | When a monitor has had no result for its interval and 10 minutes: the module is off, the host was revoked, or it may not send pings, for instance. An offline host is left to the [rule for offline hosts](../metrics-and-alerts.md#alert-rules) when one covers it. | The same |

Each is told once when it begins and once when it is over, through the
[notification channels](../notifications.md). The alerts of a monitor go to the
channels of the host it belongs to; those of a monitor of no host reach only
channels without host groups. An alert about a place goes to the channels of
that host. Messages name neither the address nor the expected text.

When more than ten monitors change within a minute, one message names them:
"37 monitors are down". One alert sends at most 10 messages an hour, so a monitor
that goes up and down all day stays quiet. All monitors of a place send at most
60, and after that one every 10 minutes. What waits is told as it is then.

### Uptime and history

The uptime of a monitor is the time it was `up` as a share of the time it was
measured, `up` or `down`. It is rounded down to two decimals, so 100 % means that
it was never down. Pauses and the time without a result count in neither, and the
measured share says how much of the time without pauses the uptime stands for.
The last 24 hours end now. The figures for 7, 30 and 90 days take whole days in
UTC with today as the last one, and none begins before the monitor was added.

| What is kept | For how long |
|---|---|
| The result of each check | 24 hours |
| Of each hour: how many checks there were, how many failed, and how long the passed ones took | 90 days |
| How long the monitor was in each state on each day | 400 days |
| The changes of its state | 400 days; of those before the last 3 days the newest 1,000 |

### What a check leaves out

- **HTTP/2 and HTTP/3.** A website is asked over HTTP/1.1. Watch a server that
  does not speak it with `tls` or `tcp`.
- **STARTTLS.** Mail servers begin in clear text on the ports 25, 143 and 587.
  `tcp` tells whether these answer. For the certificate use `tls` on a port that
  begins with TLS, such as 465 or 993.
- **Proxies.** A check goes straight to its target, also on a host whose other
  programs use a proxy.
- **Sign-ins.** A check sends no password, cookie or header of yours. Where a
  page asks for a sign-in, watch a health page, or accept the status that a
  stranger gets, such as `401`. When a proxy in front of the page asks for it,
  that status says nothing about the page.

### Watch the panel from outside

While the controller is down nothing is checked and nobody is told. Something
else has to tell you that, best a service outside your fleet. Let it ask the
panel for `/healthz`, at its [public name](panel.md) or over the tailnet, which
answers 200 without a sign-in while the controller runs. A monitor of the
panel's own name tells only that the way to it is broken.

## Before you start

- **Roles.** Only an admin adds, changes, pauses and deletes monitors. A
  monitor can belong to a host: whoever may read that host sees it, and whoever
  may operate that host may check it at once. A monitor of no host is for
  admins alone.
- **The place.** It is an enrolled host with the `monitors` module on, and the
  controller's own when you name none. Let another host check what runs on a
  host: when that host is down, a monitor it checks itself is silent. Many
  systems also name themselves in `/etc/hosts` with a loopback address. A host
  that checks this name asks itself, and tests neither the DNS record nor its
  firewall.
- **The address.** A target may be public, on your own network, on your tailnet
  or the place itself. Link-local, multicast and cloud metadata addresses, such
  as `169.254.169.254`, are refused, also when a name or a redirect leads to
  one.
- **Tokens.** Below admin an address is shown without its path and query, and
  the expected text not at all. Each change keeps both as you typed them, in the
  change record and the audit log, which admins read and nothing deletes. Use an
  address without a token, such as a health page.

## Use it in the web UI

**Monitors** in the navigation lists the monitors you may see, those that need a
look first, with their state and the reason for it, their uptime of 30 days, how
fast they answered, when their certificate ends, and the host each is **Checked
from** and **Belongs to**. The tiles and the fields above the table choose which
are shown. A line above them names each place that cannot check, or says for how
many monitors no notification channel takes the alerts, or only the certificate
warnings, which never are critical.

**Add monitor** asks for the [settings](#settings) of a new one. **Test** checks the
target once from the host you chose and says how it went. A test that fails keeps
nobody from adding the monitor. **Suggest monitors** asks your hosts for the names
Darkpanel knows already: those of proxy hosts, tunnels, DERP and Headscale servers
and the panel itself. Tick the ones you want, test them, and add up to 100 at a
time.

The menu of a monitor has **Check now**, also for an operator of its host, and for
admins **Edit**, **Pause**, **Resume** and **Delete**. A pause ends after the time
you choose, or when you resume the monitor. Choose a host in one of the fields to
pause or resume all monitors that are shown.

A monitor opens with its uptime of 24 hours, 7, 30 and 90 days, its response
times, the days with downtime, its certificate, **What happened** and its
**Settings**. The **Audit log** lists each change.

## Use it from the CLI

Commands reach the controller with an API token, which [Create the first
admin](../first-admin.md#next-an-api-token-for-the-cli) explains how to
create. Each action below has a generated command,
`darkpanel <module> <noun> <verb>`, and the
[monitors API reference](../../api/monitors.md) lists its input and output.

| Action | Command | Class | Needs | What it does |
|---|---|---|---|---|
| `monitors.monitor.create` | `darkpanel monitors monitor create` | Compensable | `admin` | Adds a monitor. |
| `monitors.monitor.update` | `darkpanel monitors monitor update` | Compensable | `admin` | Gives a monitor new settings. |
| `monitors.monitor.pause` | `darkpanel monitors monitor pause` | Compensable | `admin` | Pauses up to 200 monitors, for a time or until they are resumed. |
| `monitors.monitor.resume` | `darkpanel monitors monitor resume` | Compensable | `admin` | Checks paused monitors again. |
| `monitors.monitor.delete` | `darkpanel monitors monitor delete` | Irreversible | `admin` | Deletes a monitor with its history, after you typed its name. |
| `monitors.suggestion.add` | `darkpanel monitors suggestion add` | Compensable | `admin` | Adds up to 100 websites as monitors in one change. |
| `monitors.suggestion.list` | `darkpanel monitors suggestion list` | Read | `admin` | Lists the websites Darkpanel knows and no monitor watches. |
| `monitors.monitor.test` | `darkpanel monitors monitor test` | Read | `admin` | Takes up to 100 checks from a host once, without a monitor. |
| `monitors.monitor.check` | `darkpanel monitors monitor check` | Read | `operate` on the host of each monitor | Checks up to 50 monitors now and waits for the results. |
| `monitors.monitor.list` | `darkpanel monitors monitor list` | Read | `read` | Lists the monitors with their states, and the hosts that check them. |
| `monitors.monitor.get` | `darkpanel monitors monitor get` | Read | `read` | Shows one monitor with its settings, its uptime and its days. |
| `monitors.monitor.history` | `darkpanel monitors monitor history` | Read | `read` | Shows how fast the target answered in the last 24 hours, 7, 30 or 90 days. |
| `monitors.monitor.events` | `darkpanel monitors monitor events` | Read | `read` | Lists the state changes of a monitor, 50 at a time. |
| `monitors.alert.list` | `darkpanel monitors alert list` | Read | `read` | Lists the firing alerts and those resolved in the last 24 hours. |

```sh
darkpanel monitors monitor create --name shop --kind http --target https://shop.example.com/health
darkpanel monitors monitor create --name database --kind tcp --target db.lan:5432 --place-id <host-id> --host-id <host-id>
darkpanel monitors monitor pause --ids <monitor-id> --minutes 60
darkpanel monitors monitor history --id <monitor-id> --range 7d
darkpanel monitors suggestion add --input websites.json
darkpanel monitors monitor test --input checks.json
```

The websites of `suggestion add` and the checks of `monitor test` are lists of
objects, which have no flag. Give them in a JSON document with `--input`, or
with `--input -` on standard input. `websites.json` holds for instance:

```json
{"monitors": [{"name": "shop", "target": "https://shop.example.com/"}, {"name": "wiki", "target": "https://wiki.example.com/"}]}
```

and `checks.json`:

```json
{"checks": [{"id": "shop", "kind": "http", "target": "https://shop.example.com/", "timeoutSeconds": 10}]}
```

`monitor check` answers when the checks have ended, after 45 seconds at most.
A check that began in the last 5 seconds counts as one, and a paused monitor is
refused. `monitor test` leaves an entry in the audit log with the hosts and ports
that were tested, and nothing else.

A member sees the monitors of the hosts they may read and no others: a monitor
of another host or of no host answers `not_found`, as an unknown one does. The
place is named only to those who may read that host.

### Suggested websites

`suggestion list` offers the names Darkpanel knows already: that of the panel, of
DERP and [Headscale](headscale.md) servers, of Cloudflare tunnels, and those that
Nginx Proxy Manager serves on any host. A name that several of them know is
offered once, with the address that the first of these has for it. It belongs to
the host they name, or to none when they name two. Of the Headscale servers only
those that this controller made are offered.

Behind an access list the proxy answers 401 or 403 to a check, so both are
accepted there. The proxy does so before it asks the site. Such a monitor
therefore watches the proxy alone, and stays `up` when the site behind it is dead.
Add a second one for the inner address of the site, such as
`http://192.168.1.20:8080`, checked from a host that reaches it.

Names that begin with `*.` are left out. So are names that an `http` monitor
watches already and proxy hosts that are turned off, which the answer counts. A
host that does not answer within 10 seconds is listed as `unreadable`; the whole
read takes 40 seconds at most. One answer holds up to 300 names, in which the
hosts take turns. `unlisted` says where there are more, and these follow once some
of the others are monitored.

### Settings

| Setting | Default | Allowed |
|---|---|---|
| `name` | none; it is required | 1 to 64 letters from A to Z, digits, spaces, dots, underscores or hyphens, starting with a letter or digit; unique without regard to case |
| `kind` | none; it is required | `http`, `tcp`, `tls` or `ping`; a monitor keeps its kind |
| `target` | none; it is required | `http`: an `http` or `https` URL without a user name and without `#`. `tcp` and `tls`: `host:port`. `ping`: a host. At most 2,048 characters |
| `serverName` | the target's host | `tls` only: the name to ask for and to verify |
| `expectStatus` | `200-299` | `http` only: up to 10 codes or ranges, such as `200-299,401` |
| `expectText` | none | `http` only: up to 200 bytes, searched in the first 1 MiB of the answer |
| `noRedirects` | off | `http` only: take a redirect as the answer |
| `acceptUntrusted` | off | `http` and `tls`: accept a certificate that is not valid, such as a self-signed one. Anybody in between could then answer for the target |
| `intervalSeconds` | 60 | 30 to 3,600 |
| `timeoutSeconds` | 10 | 1 to 30, and shorter than the interval |
| `downAfter` | 3 | 1 to 10 failed checks in a row |
| `upAfter` | 2 | 1 to 5 passed checks in a row |
| `certDays` | 15 % of the certificate's lifetime, at most 21 days | `http` and `tls`: 1 to 90 days before the end of the certificate |
| `severity` | `critical` | `warning` or `critical`, of its alerts |
| `hostId` | no host | any host. Its members see the monitor, and the channels of its groups get the alerts |
| `placeId` | the controller's own host | an enrolled host with the module on; one that is offline now is accepted |

The fleet holds 500 monitors, and one host checks 200 at most.

### Changing monitors

An update takes all settings: one you leave out goes back to its default, and
the plan shows the monitor before and after. When it changes what is checked,
which is the target, the server name, the status, the text, the redirects, the
accepted certificate, the timeout or the place, the monitor starts over: it
waits for its first check, and its alert ends without a message. Any other
change keeps its state and its alert, and a new interval counts from the change
on.

A monitor outlives its hosts. The plan that revokes a host names the monitors it
checks: they are not measured until it is enrolled again or you choose another
place. Once a host is deleted its monitors belong to no host, and those it
checked need another place.

A pause ends by itself after `minutes`, from 5 to 10,080, or lasts until you
resume the monitor. It ends the alerts of the monitor without a message. An
update leaves a paused monitor paused, and pausing it again moves the end of
the pause.

The plan of a new or changed monitor names the
[notification channels](../notifications.md) that take its alerts, or says that
none does. Two alerts about a certificate are warnings whatever the severity of
the monitor: the first one before it ends, and the one about a missing
intermediate certificate. When fewer channels take these, the plan says so too.
An alert that fires goes on when you change the severity or the host, and its end
goes to the channels that got its beginning.

### Undo

- The undo of an added monitor, or of several added at once, deletes them. It is
  refused after 24 hours and once the settings of one were changed: delete the
  monitor instead.
- The undo of an update puts the former settings back. It is refused once the
  settings are not those of the update any more, when a former host was deleted
  or the former place checks 200 monitors by now, and when another monitor took
  the former name since, even if that one is gone again.
- Pause and resume take each other back.
- A deletion cannot be undone.

## What it changes on the host

Nothing. The place opens connections and sends echo requests; it writes no
file, creates no unit and keeps no table. To verify certificates it reads the
host's own list of authorities, `/etc/ssl/certs/ca-certificates.crt`. The
target sees the address of the place, and `Darkpanel-Monitor` as the name of
the program that asks.

The module is on for every host and does nothing until you name the host as a
place. An admin turns it off for a host with
`darkpanel module disable --host-id <id> --module-id monitors`.

## When something goes wrong

| Code | What it means |
|---|---|
| `monitors.limit` | The fleet has 500 monitors, or the host you chose checks 200. Choose another host to check from, or delete a monitor. An undo answers it when the former host is full: edit the monitor instead. |
| `monitors.not_running` | The controller takes no checks now, for instance while a restored backup waits for its release, or after a start until its clock is synchronised, which it waits 10 minutes for at most. Try again later. |
| `monitors.undo_refused` | A monitor is older than a day, was changed or was deleted since, or what the undo would bring back is gone. Edit or delete the monitor instead. |
| `core.undo_conflict` | A later change was about the same monitor or its former name. Undo that one first, or edit the monitor instead. |
| `request.invalid_input` | A setting is not allowed, or its kind does not use it. The answer names every such setting at once. |
| `not_found` | There is no such monitor, or it belongs to a host you may not read. |
| `auth.forbidden` | `monitor check` needs the `operate` scope on the host of each monitor, and on the whole fleet for one of no host. |

The detail of a monitor says in words why it is `down` or `unmeasured`. Some
details ask for something to be done:

| Detail | What to do |
|---|---|
| "web-1 has no list of trusted authorities" | Install the package `ca-certificates` on the place. |
| "web-1 may not send pings" | The agent may not open a raw socket, for instance since its unit was changed. Allow it, or choose another place. |
| "web-1 itself refuses to open the connection" | The system of the place forbids the connection, or has no file, port or memory left for it. |
| "web-1 was too busy for the check, or its clock jumped" | When this comes often, choose another place for some monitors or a longer interval. |
| "the agent of web-1 is too old to check", "the agent of web-1 does not know one of the settings" | Update Darkpanel on the place. |
| "web-1 was revoked", "the host it was checked from was deleted" | Choose another place, or enroll the revoked host again. |
| "the name leads to an address no monitor may check" | Correct the name's DNS record, or its line in `/etc/hosts` on the place. |
| "a redirect leads from a public address to a private one or to the checking host's network" | Watch the address behind the redirect with a monitor of its own. Or set `noRedirects` and accept the status of the redirect, such as `302`. |

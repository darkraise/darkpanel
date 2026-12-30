# Scheduled jobs

## Overview

The `jobs` module runs a command on a schedule, as root or as a login user.
Each job is a script and a pair of systemd units that Darkpanel writes, a
service that runs the script and a timer that starts the service, so its runs,
results and output are systemd's: the output is the service's journal. The
module also lists the host's other timers and its cron entries, read-only.

A job's command is a shell script that runs with the rights of its user, so
the module is fenced like the [console](console.md):

- It is off on every host until an admin turns it on for that host.
- Every job action needs the `admin` scope. A viewer sees the list without
  each job's command, which can hold secrets.
- Creating and changing a job need a session elevated by your authenticator
  code within the last 15 minutes; the web UI asks for the code, and the API
  answers `auth.step_up_required` until you give it. API tokens cannot step
  up. Deleting, enabling, disabling and running a job act on a command that
  already passed that check.

## Before you start

- Turn the module on for the host. In the web UI, the **Jobs** tab of a host
  where it is off shows **Off on this host** with **Enable** for an admin.
  From the CLI, this runs `core.module.enable`:

```sh
darkpanel module enable --host-id <host-id> --module-id jobs
```

- A job runs as root or as a login user: an account with a UID from 1000 to
  59999 whose shell `/etc/shells` lists and is not a no-login shell.
  [Users and SSH](users.md) creates one.
- Root on the host can deny the module whatever the controller asks, with
  `sudo darkpanel agent policy deny jobs`; the console guide's "Turn it off
  on the host" describes the policy file.

## Use it in the web UI

The **Jobs** tab lists the **Darkpanel jobs** with their **Name**,
**Schedule** in words, such as "Every day at 03:00", **User**, **Last
result**, such as "Failed (exit 2)" with how long ago the run began, and **Next
run**, or **Disabled**. The header counts the jobs whose last run failed. With
no job yet it shows **No Darkpanel jobs yet** and **Add job**.

systemd forgets a job's last run when its timer is stopped, as **Disable** does,
and when the host starts. The list then reads the run from the host's journal,
for as long as the journal keeps it. "Failed: interrupted" is a run that began
and has no end there, as after a power cut.

A run that fails or times out shows only here, in **Last result**; Darkpanel
sends no message about it. Let the command report by itself where that matters.
A command of several lines needs `set -e` to fail with any of them (see
[Fields](#fields)).

**Add job** opens the form: **Name**, **Description**, **Schedule**, **User**,
**Command**, **Timeout (seconds)**, **Catch up a run missed while the host was
off** and **Random delay (seconds)**. As you type a schedule, the form shows
its **Next runs**, or which forms work. Dates on the page are in
your browser's time zone; where the host has another one, the page names both. **Review change** shows
the plan, which says each field that an edit changes, before and after; of the
command, which can hold secrets, it says only the length. When the job was changed
since you opened the form, the form says so and does not go on until you load it
again.

Each job's actions menu has **Run now**, which starts it, or says that it is
still running, **View output**, **Edit**, **Enable** or **Disable**, and
**Delete**. After **Run now** the dialog shows how the run goes and how it
ended, with a button to its output. **View output** opens the journal of the
job's service from its last run on; **Since** shows the runs before it.

A page that stays open shows what the timers ran, and what somebody else started,
within a minute.

**Delete** also ends a run that is in progress, so it helps with a job that
hangs: its command is asked to end, and killed after 10 seconds. The plan says
so when the job runs. **Undo** puts the job back but does not start the run
again.

**Other scheduled tasks** lists the host's other timers and cron entries, each
with its **Source**, such as `/etc/cron.d/certbot`. Darkpanel never changes
them. The timers of its own backup plans are on the
[Backups](backups.md) tab instead.

## Use it from the CLI

Commands reach the controller with an API token, which [Create the first
admin](../first-admin.md#next-an-api-token-for-the-cli) explains how to
create. Each command below is the generated command of one action, and the
[jobs API reference](../../api/jobs.md) lists its input and output.
`--host <id or name>` picks the host. Create and update need a step-up, which
an API token cannot give, so the CLI can read, delete, enable, disable and run
jobs. Creating and changing them happen in the web UI, or as root on the host
itself with `--local`, which reaches the host's agent and no controller:

```sh
printf '%s\n' '/usr/local/bin/backup-db' | sudo darkpanel jobs job create --local --slug db-backup --schedule '*-*-* 02:30' --user root --yes
sudo darkpanel jobs job create --local --input job.json
```

The command is no flag: the terminal asks for it, or it is the one line of
standard input. One of several lines goes into a JSON file for `--input`, with
the names of the [fields](#fields), such as
`{"slug": "db-backup", "schedule": "daily", "user": "root", "command": "set -e\n…"}`.
A job made so is in the list and in the audit log like any other.

| Action | Command | What it does | Asks you |
|---|---|---|---|
| `jobs.job.list` | `darkpanel jobs job list` | Lists the Darkpanel jobs with their last start, result, exit status and next run, and the host's other timers and cron entries. | Nothing; it only reads. |
| `jobs.schedule.check` | `darkpanel jobs schedule check` | Checks a calendar expression and shows its next three runs. | Nothing; it only reads. |
| `jobs.job.create` | `darkpanel jobs job create` | Creates a job: its script, its service and its timer. | A step-up code. Undo it from the web UI, which deletes it, ends a run that is in progress and asks for a code too; the CLI's API token cannot give one. |
| `jobs.job.update` | `darkpanel jobs job update` | Changes a job's schedule, user, command or limits. | A step-up code. Undo it from the web UI, which puts the previous job back and asks for a code too; the CLI's API token cannot give one. |
| `jobs.job.delete` | `darkpanel jobs job delete` | Stops a job's timer, ends a run that is in progress and removes the job's files. The plan says when one runs. | Nothing. Undo it from the web UI, which puts the job back and asks for a step-up code; the CLI's API token cannot give one. |
| `jobs.job.enable` | `darkpanel jobs job enable` | Starts a job's timer and starts it at boot. | Nothing. Undo with `change undo`. |
| `jobs.job.disable` | `darkpanel jobs job disable` | Stops a job's timer and keeps it off at boot. | Nothing. Undo with `change undo`. |
| `jobs.job.run` | `darkpanel jobs job run` | Runs a job now. | Nothing; a run cannot be undone. |

`job list` prints the jobs first, then the other timers and the cron entries. It
leaves out what a job runs and its other settings, which `--json` prints.

```sh
darkpanel jobs job list --host web-1
darkpanel jobs schedule check --host web-1 --schedule "Mon..Fri 02:30"
darkpanel jobs job run --host web-1 --slug db-backup
darkpanel jobs job disable --host web-1 --slug db-backup
darkpanel services journal query --host web-1 --unit darkpanel-job-db-backup.service
```

### Fields

- **Name** (`slug`): lower-case letters, digits and hyphens, at most 40,
  starting with a letter or digit.
- **Schedule**: a systemd calendar expression, such as `02:30`, `Mon 04:00`,
  `daily` or `*-*-* 03:00:00`, checked with `systemd-analyze calendar`. The web
  UI also takes the five fields of cron, such as `0 2 * * 1-5`, and saves them
  as such an expression; a form without an equal, such as one with a day of the
  month and a day of the week, it refuses. The schedule is read in the
  host's time zone; for another one, add its name at the end, such as
  `*-*-* 03:00:00 UTC` or `*-*-* 03:00:00 Europe/Berlin`.
- **User**: root or a login user, as above.
- **Command**: 1 byte to 16 KiB of shell, run by `/bin/sh`. The job's result
  is that of the last command: a job whose dump fails and whose last line works
  reads "Succeeded". Begin with `set -e` to end it at the first command that
  fails:

  ```sh
  set -e
  docker exec shop-db pg_dump -U shop shop > /srv/dumps/shop.new
  mv /srv/dumps/shop.new /srv/dumps/shop.sql
  ```

  `set -e` does not see a failure on the left of a pipe, as in
  `pg_dump | gzip > file`: write the dump to a file first and compress it on a
  line of its own.
- **Timeout**: 1 minute to 24 hours, 1 hour by default; a run that takes
  longer is stopped.
- **Catch up**: run once at boot when a scheduled run was missed while the
  host was off.
- **Random delay**: delay each run by up to this many seconds, at most 1 hour.

### Turning the module off

An admin turns the module off for a host with **Turn off Jobs** below its tab.
The agent then stops every job timer and remembers which were active; turning it
on again starts those again, each at its next time from then on, but a job with
**Catch up** that missed a run meanwhile runs at once. An agent that starts with
the module off stops them. No Darkpanel job starts on the host while the module is off. A run in
progress goes on; **Delete** ends the run of a job that hangs.

A create, update or enable that reaches the host while the module is turning
off, or after the host's policy file denied jobs, still saves the job but leaves
its timer stopped, and so does undoing a delete while jobs is off. The change
says "jobs is off on this host; the job starts when jobs is turned on", and
turning jobs on starts the timer. A run that reaches the host then is refused.

## What it changes on the host

For a job named `<slug>`:

- `/etc/systemd/system/darkpanel-job-<slug>.service`: `Type=oneshot`, `User=`,
  `TimeoutStartSec=`, `LoadCredential=script:/var/lib/darkpanel/jobs/<slug>.sh`
  and `ExecStart=/bin/sh ${CREDENTIALS_DIRECTORY}/script`.
- `/etc/systemd/system/darkpanel-job-<slug>.timer`: `OnCalendar=`,
  `Persistent=` (catch up) and `RandomizedDelaySec=`.
- `/var/lib/darkpanel/jobs/<slug>.sh`, the command, mode 0700 and owned by
  root, in `/var/lib/darkpanel/jobs`, which is root-owned with mode 0700. The
  job's user can neither read nor change it: systemd hands the job a copy each
  time it starts.
- `/var/lib/systemd/timers/stamp-darkpanel-job-<slug>.timer`, where systemd keeps
  when a job with catch up last ran. Darkpanel removes it with the job.

Darkpanel records each unit file in the host's ownership store when it writes
it, and removes the record when it deletes the file. `sudo darkpanel uninstall`
stops and disables every recorded timer, then removes the units, the scripts
and the directory.

Darkpanel reads, but never changes, `/etc/crontab`, `/etc/cron.d`,
`/var/spool/cron/crontabs` and the host's other timers.

## When something goes wrong

| Code | What it means here | What you do |
|---|---|---|
| `auth.step_up_required` | Create and update need a session elevated within 15 minutes. | Enter your code when the web UI asks. |
| `auth.step_up_unavailable` | Your user has no confirmed authenticator, or the call came from an API token. | Use a signed-in browser session of a user with an authenticator. |
| `module.unavailable` | The module is off on the host, or the host's policy file denies it. | Enable the module, or allow it on the host. |
| `request.invalid_input` | An input is invalid: a name that is taken or malformed, a schedule systemd cannot read (its message says why), a user that is not root or a login user, a value out of range, or a run of a job that is still running. | Read the message and correct the input. |

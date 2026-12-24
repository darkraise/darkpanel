# ADR 0008: Integration test harness

**Requirements:** R21, R49, R75

## Status

Accepted

## Context

Success measures S1, S2, S3 and S5 need real UFW, Docker and tailscaled on
four operating systems. The owner chose QEMU/KVM on GitHub Actions on
2026-10-17. The development host is an LXC container without `/dev/kvm`.

Review finding 26 raised three problems with the first proposal. Nested
virtualization on GitHub runners is not officially supported. A scanner placed
inside a private range would be exempted by ufw-docker rules and so could not
detect exposure. IPv6 and fault injection were missing.

## Decision

- QEMU/KVM VMs on GitHub-hosted Linux runners from pinned, checksummed
  official cloud images (Ubuntu 22.04 and 24.04, Debian 12 and 13) with
  cloud-init, one operating system per matrix job. A first step checks for
  `/dev/kvm` and fails loudly if it is missing; GitHub documents nested
  virtualization as not officially supported, so this is a known risk with
  self-hosted KVM runners as the fallback.
- Per operating system the tests are split into eight groups of about 20
  minutes, one job each. A job runs two lanes at the same time; a lane runs its
  tests one after the other, and each boots its own lab of up to three VMs.
  GitHub gives 20 runners at once, so one job per test would mostly wait, and
  each would set up a machine again. The runner's 16 GB hold the VMs of two labs
  and no third, and not two of the labs with databases, which are larger. `test/harness/run-group.sh` is the only list of groups, lanes
  and commands, and a unit test holds it to the workflow and to the tests. The
  test with an xfs root filesystem has a job of its own, on one system.
- A scanner VM sits on an "internet" network addressed outside private ranges
  (198.18.0.0/15 and an IPv6 documentation prefix), so ufw-docker private-range
  exemptions cannot mask exposure; IPv4 and IPv6 are both tested.
- Fault injection: kill the agent mid-apply, reboot during an unconfirmed
  change, reboot during an update's health-check window, and ship a
  deliberately broken binary to the updater.
- Tailscale tests use a dedicated test tailnet with ephemeral auth keys stored
  as CI secrets (needed from M5).
- arm64 is covered by builds and unit tests in v1; arm64 VM tests are Unknown
  until GitHub arm64 runners are confirmed to expose KVM.
- Local runs need a KVM-capable machine; the development host is an LXC
  container that could get one if Proxmox passes `/dev/kvm` through.

## Alternatives considered

- Proxmox VMs in the owner's homelab: rejected as the primary backend; CI and
  contributors could not use it.
- Privileged Docker containers with systemd: rejected; they share the host
  kernel and cannot prove per-distribution firewall behaviour.
- Scanner on a private network: rejected; see Context.

## Consequences

- The harness epic builds image pinning, VM boot, the scanner network and
  fault injection.
- A missing `/dev/kvm` fails the job instead of skipping tests.
- M5 needs a test tailnet and CI secrets.
- arm64 VM coverage stays Unknown until confirmed.

# Accessibility

Darkpanel's web interface targets WCAG 2.1 level AA. This record covers the six core flows named in Scope and, for each flow, the success criteria that apply to it. A criterion is marked `automated` when a Vitest test checks it with `vitest-axe` or a keyboard test, and `manual` when the Playwright pass in Chromium checks it against fixtures or when it comes from a reading of a Markdown page. The Playwright pass rewrites the screenshots under `docs/accessibility/`.

```sh
pnpm -C web test
pnpm -C web exec playwright test -c playwright.config.ts
```

Set `E2E_CHROMIUM` to the path of a Chromium executable when the build that Playwright pins is not installed. The browser pass covers the default theme (blue accent, zinc surface) in light and dark mode, in Chromium only. The last run, on 2026-11-17 at 0d167f44 with Chrome Headless Shell 156.0.8078.4, passed all 88 checks.

## Scope

- Login with TOTP: the login page.
- First-admin and lockout recovery pages: `docs/user/first-admin.md` and `docs/user/lockout-recovery.md`.
- Host list: the hosts page, the page Security and the shell around them.
- Firewall change with confirm and revert: the firewall page, the rule form and the change dialog through its pending, confirm and revert states.
- Container actions: the Docker containers table, its change dialogs and the container page with the firewall allow and deny forms.
- Expose a container: the expose form of the container page and its change dialog; the Cloudflare pages, with the domains, the records of a domain, their form, details and recent changes.
- Settings, alerts and metrics: the Users, Host groups, Sign-in, Notifications and Backup destinations settings pages, the Alerts page, the host overview's Metrics section, and the list and the page of the monitors, with their dialogs; the Headscale servers and the pages of one, which show its devices, users, keys and access policy, with the dialogs that deploy, update and remove a server, sign hosts and other devices in to it, change these, choose its relays and show a new key; the WireGuard pages, with the dialogs that create a network and add and change its hosts and devices, the sheet of a host, and the configuration of a device.
- Host administration: the Security tab with its findings and checks, the sheet of one and the accept form; the Services tab with its row menus and change dialogs, and the journal panel; the Users and SSH tab with its add user and password dialogs, user sheet and SSH hardening form; the Intrusion prevention tab with its bans, settings and unban dialog; the Console terminal in its connecting, connected and closed states, with its key bar below 768 px; the Console files with the path bar, row menus, editor, save conflict and upload progress; the Jobs tab with its job form and output; the Tuning tab with swap and kernel parameters; the Backups tab with its repositories, plans, runs and snapshots, the repository setup and recovery kit dialogs, the plan form, the snapshot browser and the restore dialog; the Databases tab with its instances and kept data volumes, the instance sheet, the forms, and the dialogs that show a password; the Stacks tab with its stacks, the stack sheet, its deploys, the keys the policy refuses, the steps that add a stack, and the secrets, key, trust, edit and delete forms; the WireGuard tab with the host's networks and their connections, and what is no part of them.

The confirm and revert states covered are those of a revertible change. A composite change that waits for confirmation, such as a public deploy of Nginx Proxy Manager with the firewall integration on, shows the same countdown with Confirm and Revert in the change dialog, counted to the deadline of its last step. The Vitest tests of the change dialog (`web/src/components/change-dialog.test.tsx` and `web/src/components/change-dialog.a11y.test.tsx`) check that state; the browser pass does not render it.

The contrast evidence covers the default accent (blue) and surface (zinc) in both modes. The record does not cover other accent or surface choices of the theme switcher, other browsers, or screen readers other than the accessible-name check of the change dialog.

## Criteria

### Login with TOTP

| Criterion | Level | Method | Evidence |
|---|---|---|---|
| 1.1.1 Non-text content | A | automated | `web/src/pages/login.a11y.test.tsx` |
| 1.3.1 Info and relationships | A | automated | `web/src/pages/login.a11y.test.tsx` |
| 3.3.2 Labels or instructions | A | automated | `web/src/pages/login.a11y.test.tsx` |
| 4.1.2 Name, role, value | A | automated | `web/src/pages/login.a11y.test.tsx` |
| 2.1.1 Keyboard | A | automated | `web/src/pages/login.a11y.test.tsx` |
| 2.4.3 Focus order | A | automated | `web/src/pages/login.a11y.test.tsx`, `web/e2e/busy-buttons.pw.ts` (Sign in keeps the focus while it works and when it is refused) |
| 2.4.2 Page titled | A | automated | `web/src/pages/login.a11y.test.tsx` |
| 3.3.1 Error identification | A | automated | `web/src/pages/login.a11y.test.tsx` |
| 4.1.3 Status messages | AA | automated | `web/src/pages/login.a11y.test.tsx` |
| 1.4.3 Contrast (minimum) | AA | manual | `web/e2e/a11y.pw.ts`, `docs/accessibility/login-light-contrast.png`, `docs/accessibility/login-dark-contrast.png` |
| 1.4.4 Resize text | AA | manual | `web/e2e/a11y.pw.ts`, `docs/accessibility/login-light-zoom-200.png`, `docs/accessibility/login-dark-zoom-200.png` |
| 1.4.10 Reflow | AA | manual | `web/e2e/a11y.pw.ts`, `docs/accessibility/login-light-reflow-320.png`, `docs/accessibility/login-dark-reflow-320.png` |
| 1.4.11 Non-text contrast | AA | manual | `web/e2e/a11y.pw.ts` |
| 2.4.7 Focus visible | AA | manual | `web/e2e/a11y.pw.ts` |

### First-admin and lockout recovery pages

| Criterion | Level | Method | Evidence |
|---|---|---|---|
| 1.3.1 Info and relationships | A | manual | `docs/user/first-admin.md`, `docs/user/lockout-recovery.md` |
| 2.4.2 Page titled | A | manual | `docs/user/first-admin.md`, `docs/user/lockout-recovery.md` |

Both pages were read on 2026-11-05 for heading order and for link text that names its target.

### Host list

| Criterion | Level | Method | Evidence |
|---|---|---|---|
| 1.1.1 Non-text content | A | automated | `web/src/pages/hosts.a11y.test.tsx`, `web/src/pages/security.a11y.test.tsx`, `web/src/pages/host.a11y.test.tsx`, `web/src/pages/host-overview.a11y.test.tsx`, `web/src/pages/rollouts.a11y.test.tsx`, `web/src/pages/audit.a11y.test.tsx`, `web/src/pages/tokens.a11y.test.tsx`, `web/src/pages/tailnet-devices.a11y.test.tsx`, `web/src/pages/create-host-dialog.a11y.test.tsx`, `web/src/pages/change.a11y.test.tsx`, `web/src/pages/change-actions.a11y.test.tsx`, `web/src/modules/tailnet/global.a11y.test.tsx`, `web/src/modules/derp/global.a11y.test.tsx` |
| 1.3.1 Info and relationships | A | automated | `web/src/pages/hosts.a11y.test.tsx`, `web/src/pages/security.a11y.test.tsx`, `web/src/pages/host.a11y.test.tsx`, `web/src/pages/host-overview.a11y.test.tsx`, `web/src/pages/rollouts.a11y.test.tsx`, `web/src/pages/audit.a11y.test.tsx`, `web/src/pages/tokens.a11y.test.tsx`, `web/src/pages/tailnet-devices.a11y.test.tsx`, `web/src/pages/create-host-dialog.a11y.test.tsx`, `web/src/pages/change.a11y.test.tsx`, `web/src/pages/change-actions.a11y.test.tsx`, `web/src/modules/tailnet/global.a11y.test.tsx`, `web/src/modules/derp/global.a11y.test.tsx` |
| 3.3.2 Labels or instructions | A | automated | `web/src/pages/hosts.a11y.test.tsx`, `web/src/pages/host.a11y.test.tsx`, `web/src/pages/audit.a11y.test.tsx`, `web/src/pages/tokens.a11y.test.tsx`, `web/src/pages/create-host-dialog.a11y.test.tsx`, `web/src/pages/change.a11y.test.tsx`, `web/src/pages/change-actions.a11y.test.tsx`, `web/src/modules/tailnet/global.a11y.test.tsx`, `web/src/modules/derp/global.a11y.test.tsx` |
| 4.1.2 Name, role, value | A | automated | `web/src/pages/hosts.a11y.test.tsx`, `web/src/pages/security.a11y.test.tsx`, `web/src/pages/host.a11y.test.tsx`, `web/src/pages/host-overview.a11y.test.tsx`, `web/src/pages/rollouts.a11y.test.tsx`, `web/src/pages/audit.a11y.test.tsx`, `web/src/pages/tokens.a11y.test.tsx`, `web/src/pages/tailnet-devices.a11y.test.tsx`, `web/src/pages/create-host-dialog.a11y.test.tsx`, `web/src/pages/change.a11y.test.tsx`, `web/src/pages/change-actions.a11y.test.tsx`, `web/src/modules/tailnet/global.a11y.test.tsx`, `web/src/modules/derp/global.a11y.test.tsx` |
| 2.1.1 Keyboard | A | automated | `web/src/pages/audit.a11y.test.tsx`, `web/src/pages/tokens.a11y.test.tsx`, `web/src/pages/create-host-dialog.a11y.test.tsx`, `web/src/pages/change.a11y.test.tsx`, `web/src/pages/change-actions.a11y.test.tsx`, `web/src/modules/tailnet/global.a11y.test.tsx` |
| 2.4.3 Focus order | A | automated | `web/src/pages/audit.a11y.test.tsx`, `web/src/pages/tokens.a11y.test.tsx`, `web/src/pages/create-host-dialog.a11y.test.tsx`, `web/src/pages/change.a11y.test.tsx`, `web/src/pages/change-actions.a11y.test.tsx`, `web/src/modules/tailnet/global.a11y.test.tsx`, `web/e2e/busy-buttons.pw.ts` (Load older entries keeps the focus while it loads, and the end of the log takes it) |
| 2.1.2 No keyboard trap | A | automated | `web/src/pages/tokens.a11y.test.tsx`, `web/src/pages/create-host-dialog.a11y.test.tsx`, `web/src/pages/change.a11y.test.tsx`, `web/src/pages/change-actions.a11y.test.tsx` |
| 2.4.2 Page titled | A | automated | `web/src/pages/hosts.a11y.test.tsx`, `web/src/pages/host.a11y.test.tsx`, `web/src/pages/audit.a11y.test.tsx`, `web/src/pages/tokens.a11y.test.tsx`, `web/src/pages/change.a11y.test.tsx`, `web/src/modules/tailnet/global.a11y.test.tsx`, `web/src/modules/derp/global.a11y.test.tsx` |
| 3.3.1 Error identification | A | automated | `web/src/pages/hosts.a11y.test.tsx`, `web/src/pages/host.a11y.test.tsx`, `web/src/pages/audit.a11y.test.tsx`, `web/src/pages/tokens.a11y.test.tsx`, `web/src/pages/change-actions.a11y.test.tsx`, `web/src/pages/create-host-dialog.a11y.test.tsx`, `web/src/pages/change.a11y.test.tsx` |
| 4.1.3 Status messages | AA | automated | `web/src/pages/create-host-dialog.a11y.test.tsx`, `web/src/pages/change-actions.a11y.test.tsx` |
| 1.4.3 Contrast (minimum) | AA | manual | `web/e2e/a11y.pw.ts`, `docs/accessibility/hosts-light-contrast.png`, `docs/accessibility/hosts-dark-contrast.png` |
| 1.4.4 Resize text | AA | manual | `web/e2e/a11y.pw.ts`, `docs/accessibility/hosts-light-zoom-200.png`, `docs/accessibility/hosts-dark-zoom-200.png` |
| 1.4.10 Reflow | AA | manual | `web/e2e/a11y.pw.ts`, `docs/accessibility/hosts-light-reflow-320.png`, `docs/accessibility/hosts-dark-reflow-320.png` |
| 1.4.11 Non-text contrast | AA | manual | `web/e2e/a11y.pw.ts` |
| 2.4.7 Focus visible | AA | manual | `web/e2e/a11y.pw.ts` |

### Firewall change with confirm and revert

| Criterion | Level | Method | Evidence |
|---|---|---|---|
| 1.1.1 Non-text content | A | automated | `web/src/components/change-dialog.a11y.test.tsx`, `web/src/modules/firewall/firewall-change.a11y.test.tsx`, `web/src/modules/firewall/firewall-page.a11y.test.tsx`, `web/src/modules/firewall/rule-form.a11y.test.tsx`, `web/src/modules/firewall/rules-table.a11y.test.tsx`, `web/src/modules/firewall/snapshots-panel.a11y.test.tsx`, `web/src/modules/firewall/state-controls.a11y.test.tsx`, `web/src/modules/firewall/status-panel.a11y.test.tsx`, `web/src/modules/firewall/exposure-page.a11y.test.tsx`, `web/src/modules/firewall/docker-panel.a11y.test.tsx`, `web/src/modules/firewall/docker-backend-dialog.a11y.test.tsx` |
| 1.3.1 Info and relationships | A | automated | `web/src/components/change-dialog.a11y.test.tsx`, `web/src/modules/firewall/firewall-change.a11y.test.tsx`, `web/src/modules/firewall/firewall-page.a11y.test.tsx`, `web/src/modules/firewall/rule-form.a11y.test.tsx`, `web/src/modules/firewall/rules-table.a11y.test.tsx`, `web/src/modules/firewall/snapshots-panel.a11y.test.tsx`, `web/src/modules/firewall/state-controls.a11y.test.tsx`, `web/src/modules/firewall/status-panel.a11y.test.tsx`, `web/src/modules/firewall/exposure-page.a11y.test.tsx`, `web/src/modules/firewall/docker-panel.a11y.test.tsx`, `web/src/modules/firewall/docker-backend-dialog.a11y.test.tsx` |
| 3.3.2 Labels or instructions | A | automated | `web/src/components/change-dialog.a11y.test.tsx`, `web/src/modules/firewall/firewall-change.a11y.test.tsx`, `web/src/modules/firewall/firewall-page.a11y.test.tsx`, `web/src/modules/firewall/rule-form.a11y.test.tsx`, `web/src/modules/firewall/rules-table.a11y.test.tsx`, `web/src/modules/firewall/snapshots-panel.a11y.test.tsx`, `web/src/modules/firewall/state-controls.a11y.test.tsx`, `web/src/modules/firewall/status-panel.a11y.test.tsx`, `web/src/modules/firewall/exposure-page.a11y.test.tsx`, `web/src/modules/firewall/docker-panel.a11y.test.tsx`, `web/src/modules/firewall/docker-backend-dialog.a11y.test.tsx` |
| 4.1.2 Name, role, value | A | automated | `web/src/components/change-dialog.a11y.test.tsx`, `web/src/modules/firewall/firewall-change.a11y.test.tsx`, `web/src/modules/firewall/firewall-page.a11y.test.tsx`, `web/src/modules/firewall/rule-form.a11y.test.tsx`, `web/src/modules/firewall/rules-table.a11y.test.tsx`, `web/src/modules/firewall/snapshots-panel.a11y.test.tsx`, `web/src/modules/firewall/state-controls.a11y.test.tsx`, `web/src/modules/firewall/status-panel.a11y.test.tsx`, `web/src/modules/firewall/exposure-page.a11y.test.tsx`, `web/src/modules/firewall/docker-panel.a11y.test.tsx`, `web/src/modules/firewall/docker-backend-dialog.a11y.test.tsx` |
| 2.1.1 Keyboard | A | automated | `web/src/components/change-dialog.a11y.test.tsx`, `web/src/modules/firewall/firewall-change.a11y.test.tsx`, `web/src/modules/firewall/firewall-page.a11y.test.tsx`, `web/src/modules/firewall/rule-form.a11y.test.tsx`, `web/src/modules/firewall/rules-table.a11y.test.tsx`, `web/src/modules/firewall/snapshots-panel.a11y.test.tsx`, `web/src/modules/firewall/state-controls.a11y.test.tsx`, `web/src/modules/firewall/status-panel.a11y.test.tsx`, `web/src/modules/firewall/exposure-page.a11y.test.tsx`, `web/src/modules/firewall/docker-backend-dialog.a11y.test.tsx` |
| 2.4.3 Focus order | A | automated | `web/src/components/change-dialog.a11y.test.tsx`, `web/src/modules/firewall/firewall-change.a11y.test.tsx`, `web/src/modules/firewall/firewall-page.a11y.test.tsx`, `web/src/modules/firewall/rule-form.a11y.test.tsx`, `web/src/modules/firewall/rules-table.a11y.test.tsx`, `web/src/modules/firewall/snapshots-panel.a11y.test.tsx`, `web/src/modules/firewall/state-controls.a11y.test.tsx`, `web/src/modules/firewall/status-panel.a11y.test.tsx`, `web/src/modules/firewall/exposure-page.a11y.test.tsx`, `web/src/modules/firewall/docker-panel.a11y.test.tsx`, `web/src/modules/firewall/docker-backend-dialog.a11y.test.tsx`, `web/e2e/busy-buttons.pw.ts` (the focus stays on Apply when it is refused, is on the state of the change while that runs or waits for Confirm, and on Close once it has ended) |
| 2.1.2 No keyboard trap | A | automated | `web/src/components/change-dialog.a11y.test.tsx`, `web/src/modules/firewall/firewall-change.a11y.test.tsx`, `web/src/modules/firewall/rule-form.a11y.test.tsx`, `web/src/modules/firewall/rules-table.a11y.test.tsx`, `web/src/modules/firewall/snapshots-panel.a11y.test.tsx`, `web/src/modules/firewall/state-controls.a11y.test.tsx`, `web/src/modules/firewall/status-panel.a11y.test.tsx`, `web/src/modules/firewall/docker-backend-dialog.a11y.test.tsx` |
| 2.4.2 Page titled | A | automated | `web/src/pages/host.a11y.test.tsx` |
| 3.3.1 Error identification | A | automated | `web/src/components/change-dialog.a11y.test.tsx`, `web/src/modules/firewall/exposure-page.a11y.test.tsx` |
| 4.1.3 Status messages | AA | automated | `web/src/components/change-dialog.a11y.test.tsx` |
| 1.4.3 Contrast (minimum) | AA | manual | `web/e2e/a11y.pw.ts`, `docs/accessibility/firewall-change-plan-light-contrast.png`, `docs/accessibility/firewall-change-plan-dark-contrast.png`, `docs/accessibility/firewall-change-applied-light-contrast.png`, `docs/accessibility/firewall-change-applied-dark-contrast.png` |
| 1.4.4 Resize text | AA | manual | `web/e2e/a11y.pw.ts`, `docs/accessibility/firewall-change-plan-light-zoom-200.png`, `docs/accessibility/firewall-change-plan-dark-zoom-200.png`, `docs/accessibility/firewall-change-applied-light-zoom-200.png`, `docs/accessibility/firewall-change-applied-dark-zoom-200.png` |
| 1.4.10 Reflow | AA | manual | `web/e2e/a11y.pw.ts`, `docs/accessibility/firewall-change-plan-light-reflow-320.png`, `docs/accessibility/firewall-change-plan-dark-reflow-320.png`, `docs/accessibility/firewall-change-applied-light-reflow-320.png`, `docs/accessibility/firewall-change-applied-dark-reflow-320.png` |
| 1.4.11 Non-text contrast | AA | manual | `web/e2e/a11y.pw.ts` |
| 2.4.7 Focus visible | AA | manual | `web/e2e/a11y.pw.ts` |
| 4.1.2 Name, role, value | A | manual | `web/e2e/a11y.pw.ts`, `docs/accessibility/firewall-change-plan-light-names.png`, `docs/accessibility/firewall-change-plan-dark-names.png`, `docs/accessibility/firewall-change-applied-light-names.png`, `docs/accessibility/firewall-change-applied-dark-names.png` |

### Container actions

| Criterion | Level | Method | Evidence |
|---|---|---|---|
| 1.1.1 Non-text content | A | automated | `web/src/modules/docker/containers-tab.a11y.test.tsx`, `web/src/modules/docker/docker-change.a11y.test.tsx`, `web/src/modules/docker/container-page.a11y.test.tsx`, `web/src/modules/firewall/container-actions.a11y.test.tsx` |
| 1.3.1 Info and relationships | A | automated | `web/src/modules/docker/containers-tab.a11y.test.tsx`, `web/src/modules/docker/docker-change.a11y.test.tsx`, `web/src/modules/docker/container-page.a11y.test.tsx`, `web/src/modules/firewall/container-actions.a11y.test.tsx` |
| 3.3.2 Labels or instructions | A | automated | `web/src/modules/docker/containers-tab.a11y.test.tsx`, `web/src/modules/docker/docker-change.a11y.test.tsx`, `web/src/modules/docker/container-page.a11y.test.tsx`, `web/src/modules/firewall/container-actions.a11y.test.tsx` |
| 4.1.2 Name, role, value | A | automated | `web/src/modules/docker/containers-tab.a11y.test.tsx`, `web/src/modules/docker/docker-change.a11y.test.tsx`, `web/src/modules/docker/container-page.a11y.test.tsx`, `web/src/modules/firewall/container-actions.a11y.test.tsx` |
| 2.1.1 Keyboard | A | automated | `web/src/modules/docker/containers-tab.a11y.test.tsx`, `web/src/modules/docker/container-page.a11y.test.tsx`, `web/src/modules/firewall/container-actions.a11y.test.tsx` |
| 2.4.3 Focus order | A | automated | `web/src/modules/docker/containers-tab.a11y.test.tsx`, `web/src/modules/docker/docker-change.a11y.test.tsx`, `web/src/modules/docker/container-page.a11y.test.tsx`, `web/src/modules/firewall/container-actions.a11y.test.tsx` |
| 2.1.2 No keyboard trap | A | automated | `web/src/modules/docker/containers-tab.a11y.test.tsx`, `web/src/modules/docker/docker-change.a11y.test.tsx`, `web/src/modules/firewall/container-actions.a11y.test.tsx` |
| 2.4.2 Page titled | A | automated | `web/src/pages/host.a11y.test.tsx` |
| 3.3.1 Error identification | A | automated | `web/src/components/change-dialog.a11y.test.tsx`, `web/src/modules/docker/containers-tab.a11y.test.tsx`, `web/src/modules/docker/container-page.a11y.test.tsx`, `web/src/modules/firewall/container-actions.a11y.test.tsx` |
| 4.1.3 Status messages | AA | automated | `web/src/components/change-dialog.a11y.test.tsx` |
| 1.4.3 Contrast (minimum) | AA | manual | `web/e2e/a11y.pw.ts`, `docs/accessibility/container-actions-list-light-contrast.png`, `docs/accessibility/container-actions-list-dark-contrast.png`, `docs/accessibility/container-actions-dialog-light-contrast.png`, `docs/accessibility/container-actions-dialog-dark-contrast.png`, `docs/accessibility/container-page-light-contrast.png`, `docs/accessibility/container-page-dark-contrast.png` |
| 1.4.4 Resize text | AA | manual | `web/e2e/a11y.pw.ts`, `docs/accessibility/container-actions-list-light-zoom-200.png`, `docs/accessibility/container-actions-list-dark-zoom-200.png`, `docs/accessibility/container-actions-dialog-light-zoom-200.png`, `docs/accessibility/container-actions-dialog-dark-zoom-200.png`, `docs/accessibility/container-page-light-zoom-200.png`, `docs/accessibility/container-page-dark-zoom-200.png` |
| 1.4.10 Reflow | AA | manual | `web/e2e/a11y.pw.ts`, `docs/accessibility/container-actions-list-light-reflow-320.png`, `docs/accessibility/container-actions-list-dark-reflow-320.png`, `docs/accessibility/container-actions-dialog-light-reflow-320.png`, `docs/accessibility/container-actions-dialog-dark-reflow-320.png`, `docs/accessibility/container-page-light-reflow-320.png`, `docs/accessibility/container-page-dark-reflow-320.png` |
| 1.4.11 Non-text contrast | AA | manual | `web/e2e/a11y.pw.ts` |
| 2.4.7 Focus visible | AA | manual | `web/e2e/a11y.pw.ts` |
| 4.1.2 Name, role, value | A | manual | `web/e2e/a11y.pw.ts`, `docs/accessibility/container-actions-dialog-light-names.png`, `docs/accessibility/container-actions-dialog-dark-names.png` |

### Expose a container

| Criterion | Level | Method | Evidence |
|---|---|---|---|
| 1.1.1 Non-text content | A | automated | `web/src/modules/cloudflare/container-actions.a11y.test.tsx`, `web/src/modules/cloudflare/expose-dialog.a11y.test.tsx`, `web/src/modules/cloudflare/cloudflare-change.a11y.test.tsx`, `web/src/modules/cloudflare/global.a11y.test.tsx`, `web/src/modules/npm/container-actions.a11y.test.tsx`, `web/src/modules/npm/npm-change.a11y.test.tsx`, `web/src/modules/cloudflare/dns/dns-pages.a11y.test.tsx` |
| 1.3.1 Info and relationships | A | automated | `web/src/modules/cloudflare/container-actions.a11y.test.tsx`, `web/src/modules/cloudflare/expose-dialog.a11y.test.tsx`, `web/src/modules/cloudflare/cloudflare-change.a11y.test.tsx`, `web/src/modules/cloudflare/global.a11y.test.tsx`, `web/src/modules/npm/container-actions.a11y.test.tsx`, `web/src/modules/npm/npm-change.a11y.test.tsx`, `web/src/modules/cloudflare/dns/dns-pages.a11y.test.tsx` |
| 3.3.2 Labels or instructions | A | automated | `web/src/modules/cloudflare/container-actions.a11y.test.tsx`, `web/src/modules/cloudflare/expose-dialog.a11y.test.tsx`, `web/src/modules/cloudflare/cloudflare-change.a11y.test.tsx`, `web/src/modules/cloudflare/global.a11y.test.tsx`, `web/src/modules/npm/container-actions.a11y.test.tsx`, `web/src/modules/npm/npm-change.a11y.test.tsx`, `web/src/modules/cloudflare/dns/dns-pages.a11y.test.tsx` |
| 4.1.2 Name, role, value | A | automated | `web/src/modules/cloudflare/container-actions.a11y.test.tsx`, `web/src/modules/cloudflare/expose-dialog.a11y.test.tsx`, `web/src/modules/cloudflare/cloudflare-change.a11y.test.tsx`, `web/src/modules/cloudflare/global.a11y.test.tsx`, `web/src/modules/npm/container-actions.a11y.test.tsx`, `web/src/modules/npm/npm-change.a11y.test.tsx`, `web/src/modules/cloudflare/dns/dns-pages.a11y.test.tsx` |
| 2.1.1 Keyboard | A | automated | `web/src/modules/cloudflare/container-actions.a11y.test.tsx`, `web/src/modules/cloudflare/expose-dialog.a11y.test.tsx`, `web/src/modules/cloudflare/global.a11y.test.tsx`, `web/src/modules/npm/container-actions.a11y.test.tsx`, `web/src/modules/cloudflare/dns/dns-pages.a11y.test.tsx` |
| 2.4.3 Focus order | A | automated | `web/src/modules/cloudflare/container-actions.a11y.test.tsx`, `web/src/modules/cloudflare/expose-dialog.a11y.test.tsx`, `web/src/modules/cloudflare/cloudflare-change.a11y.test.tsx`, `web/src/modules/cloudflare/global.a11y.test.tsx`, `web/src/modules/npm/container-actions.a11y.test.tsx`, `web/src/modules/npm/npm-change.a11y.test.tsx`, `web/src/modules/cloudflare/dns/dns-pages.a11y.test.tsx` |
| 2.1.2 No keyboard trap | A | automated | `web/src/modules/cloudflare/expose-dialog.a11y.test.tsx`, `web/src/modules/cloudflare/cloudflare-change.a11y.test.tsx`, `web/src/modules/npm/container-actions.a11y.test.tsx`, `web/src/modules/npm/npm-change.a11y.test.tsx`, `web/src/modules/cloudflare/dns/dns-pages.a11y.test.tsx` |
| 2.4.2 Page titled | A | automated | `web/src/modules/cloudflare/global.a11y.test.tsx` |
| 3.3.1 Error identification | A | automated | `web/src/components/change-dialog.a11y.test.tsx`, `web/src/modules/cloudflare/container-actions.a11y.test.tsx`, `web/src/modules/cloudflare/expose-dialog.a11y.test.tsx`, `web/src/modules/npm/container-actions.a11y.test.tsx`, `web/src/modules/cloudflare/dns/dns-pages.a11y.test.tsx` |
| 4.1.3 Status messages | AA | automated | `web/src/components/change-dialog.a11y.test.tsx` |
| 1.4.3 Contrast (minimum) | AA | manual | `web/e2e/a11y.pw.ts`, `docs/accessibility/container-page-light-contrast.png`, `docs/accessibility/container-page-dark-contrast.png`, `docs/accessibility/expose-plan-light-contrast.png`, `docs/accessibility/expose-plan-dark-contrast.png` |
| 1.4.4 Resize text | AA | manual | `web/e2e/a11y.pw.ts`, `docs/accessibility/container-page-light-zoom-200.png`, `docs/accessibility/container-page-dark-zoom-200.png`, `docs/accessibility/expose-plan-light-zoom-200.png`, `docs/accessibility/expose-plan-dark-zoom-200.png` |
| 1.4.10 Reflow | AA | manual | `web/e2e/a11y.pw.ts`, `docs/accessibility/container-page-light-reflow-320.png`, `docs/accessibility/container-page-dark-reflow-320.png`, `docs/accessibility/expose-plan-light-reflow-320.png`, `docs/accessibility/expose-plan-dark-reflow-320.png` |
| 1.4.11 Non-text contrast | AA | manual | `web/e2e/a11y.pw.ts` |
| 2.4.7 Focus visible | AA | manual | `web/e2e/a11y.pw.ts` |
| 4.1.2 Name, role, value | A | manual | `web/e2e/a11y.pw.ts`, `docs/accessibility/expose-plan-light-names.png`, `docs/accessibility/expose-plan-dark-names.png` |

### Settings, alerts and metrics

| Criterion | Level | Method | Evidence |
|---|---|---|---|
| 1.1.1 Non-text content | A | automated | `web/src/pages/m10.a11y.test.tsx` (each metrics chart is an image named by its latest, min and max), `web/src/modules/monitors/monitors.a11y.test.tsx` (the strip of days is an image named by its counts), `web/src/modules/wireguard/wireguard.a11y.test.tsx` (the QR code of a configuration is an image with its name, and the text stands beside it) |
| 1.3.1 Info and relationships | A | automated | `web/src/pages/m10.a11y.test.tsx`, `web/src/pages/backup-destinations.a11y.test.tsx`, `web/src/modules/monitors/monitors.a11y.test.tsx`, `web/src/modules/headscale/headscale.a11y.test.tsx`, `web/src/modules/wireguard/wireguard.a11y.test.tsx` |
| 1.4.10 Reflow | AA | automated | `web/e2e/m10-layout.pw.ts` (tables stack as cards at 375 px, no sideways scroll), `web/e2e/m12-destinations.pw.ts` (so does the destinations table, with nothing of a host out of sight), `web/e2e/m12-layout.pw.ts`, `web/e2e/monitors-layout.pw.ts` (the monitors, their dialogs and the Alerts page in every state), `web/e2e/m14-headscale.pw.ts`, `web/e2e/m14-wireguard.pw.ts` |
| 2.1.1 Keyboard | A | automated | `web/src/pages/m10.a11y.test.tsx`, `web/src/pages/host-metrics.test.tsx` (the range is a radio group moved by arrow keys), `web/e2e/m12-destinations.pw.ts` (a destination added, its key copied and tested, one edited so that a host its plan named is left out, and one deleted with its hosts given up, by keyboard alone), `web/e2e/monitors.pw.ts` (monitors tested, added, paused, resumed, checked and deleted, and suggestions added, by keyboard alone), `web/e2e/m14-headscale.pw.ts` (a server deployed, a host added to it, the server unpublished, a key created and a device deleted by keyboard alone), `web/e2e/m14-wireguard.pw.ts` (a network made, a device added and a host removed by keyboard alone) |
| 2.1.2 No keyboard trap | A | automated | `web/src/pages/m10.a11y.test.tsx` (Escape closes each dialog and returns focus to its trigger) |
| 2.4.3 Focus order | A | automated | `web/src/pages/m10.a11y.test.tsx`, `web/e2e/busy-buttons.pw.ts` (Send test keeps the focus while it sends), `web/src/pages/alerts.test.tsx` (the rules and Retry keep it while alerts that were never read are asked for again), `web/src/modules/monitors/monitors-page.test.tsx` (Check now keeps the focus while it runs, also when the row moves; what holds a button that goes takes it, such as the list from a row and the heading from a notice; a pause opens at its first choice, and leaving its review leads back to the form, and that to its button), `web/src/modules/monitors/monitor-page.test.tsx` (the button keeps it when it turns from Resume into Check now), `web/src/modules/monitors/monitor-form.test.tsx` (the first refused field has the focus, also in the folded section Timing), `web/src/pages/backup-destinations.test.tsx` (the first field in error takes it; the button in a host's line that opened the form gets it back; the page's heading takes it from a row that goes), `web/e2e/m12-destinations.pw.ts` (the field the controller refused takes it, and the page's button once the deleted row is gone), `web/e2e/m14-headscale.pw.ts` (it returns to the button or menu that asked, or to another button when that is gone), `web/e2e/m14-wireguard.pw.ts` (it returns to the button that asked, and goes to the button of the table when a row is gone) |
| 3.3.1 Error identification | A | automated | `web/src/pages/backup-destinations.test.tsx` (what the controller refuses is tied to its field, a missing new key pair and a host that uses the destination no more to their boxes), `web/src/modules/headscale/headscale.a11y.test.tsx` (a wrong name and a refused tag are told at their fields, and the first one takes the focus), `web/src/modules/wireguard/wireguard.a11y.test.tsx` (each host that refuses to join a new network says so at its check box, and a refused address and MTU at their fields; the first one takes the focus) |
| 4.1.2 Name, role, value | A | automated | `web/src/pages/m10.a11y.test.tsx`, `web/src/pages/backup-destinations.a11y.test.tsx`, `web/src/modules/monitors/monitors.a11y.test.tsx`, `web/src/modules/headscale/headscale.a11y.test.tsx`, `web/src/modules/wireguard/wireguard.a11y.test.tsx` |
| 4.1.3 Status messages | AA | automated | `web/src/modules/monitors/monitors-page.test.tsx` (the result of Check now is a status message), `web/src/modules/monitors/monitor-form.test.tsx` and `web/src/modules/monitors/suggest-dialog.test.tsx` (that of a test too) |

### Host administration

| Criterion | Level | Method | Evidence |
|---|---|---|---|
| 1.3.1 Info and relationships | A | automated | `web/src/modules/baseline/report-page.a11y.test.tsx`, `web/src/modules/baseline/finding-sheet.a11y.test.tsx`, `web/src/modules/baseline/accept-dialog.a11y.test.tsx` |
| 1.4.3 Contrast (minimum) | AA | manual | `web/e2e/baseline-layout.pw.ts` (the tab, a sheet, the accept form, its review and the page Security, in both themes) |
| 1.4.10 Reflow | AA | automated | `web/e2e/baseline-layout.pw.ts`, `web/e2e/baseline-boards.pw.ts` (the findings, checks and hosts tables stack as cards at 375 px, no sideways scroll, with 300 findings and 200 hosts as well) |
| 2.1.1 Keyboard | A | automated | `web/e2e/baseline.pw.ts` (a finding opened, its command copied, accepted and withdrawn, and the page of a remedy opened and left with Back, by keyboard alone) |
| 2.4.3 Focus order | A | automated | `web/src/modules/baseline/report-page.test.tsx`, `web/e2e/baseline.pw.ts` (a sheet opens on its title and gives the focus back to its row, or to the chosen tab when the row is gone; Check now keeps it while a check runs) |
| 3.3.1 Error identification | A | automated | `web/src/modules/baseline/accept-fields.test.tsx`, `web/e2e/baseline.pw.ts` (the errors of the reason and the last day are tied to their fields, also for a day that is typed only in part) |
| 4.1.2 Name, role, value | A | automated | `web/src/modules/baseline/report-page.a11y.test.tsx`, `web/src/modules/baseline/finding-sheet.a11y.test.tsx`, `web/src/modules/baseline/accept-dialog.a11y.test.tsx` |
| 4.1.3 Status messages | AA | automated | `web/src/modules/baseline/report-view.test.tsx` (a check is a status message from its start to its failure, in one place and without the time that passes) |
| 1.3.1 Info and relationships | A | automated | `web/src/modules/services/services-page.a11y.test.tsx` |
| 4.1.2 Name, role, value | A | automated | `web/src/modules/services/services-page.a11y.test.tsx` |
| 4.1.3 Status messages | AA | automated | `web/src/modules/services/services-page.a11y.test.tsx` (Reconnecting… and Following paused are status messages) |
| 1.3.1 Info and relationships | A | automated | `web/src/modules/users/users-page.a11y.test.tsx` |
| 3.3.1 Error identification | A | automated | `web/src/modules/users/users-page.a11y.test.tsx` (name, key and password errors are tied to their fields) |
| 2.4.3 Focus order | A | automated | `web/src/modules/users/users-page.test.tsx` (Escape closes the dialog above the sheet and not the sheet) |
| 4.1.2 Name, role, value | A | automated | `web/src/modules/users/users-page.a11y.test.tsx` |
| 1.3.1 Info and relationships | A | automated | `web/src/modules/fail2ban/fail2ban-page.a11y.test.tsx` |
| 3.3.1 Error identification | A | automated | `web/src/modules/fail2ban/fail2ban-page.a11y.test.tsx` (the ignore entry's error is tied to its field) |
| 4.1.2 Name, role, value | A | automated | `web/src/modules/fail2ban/fail2ban-page.a11y.test.tsx` |
| 2.1.2 No keyboard trap | A | automated | `web/src/modules/console/terminal-view.test.tsx` (Ctrl+Shift+L moves focus from the terminal to its toolbar) |
| 4.1.2 Name, role, value | A | automated | `web/src/modules/console/console-page.a11y.test.tsx` |
| 4.1.3 Status messages | AA | automated | `web/src/modules/console/console-page.a11y.test.tsx` (the terminal state is a status message) |
| 1.3.1 Info and relationships | A | automated | `web/src/modules/console/files-view.a11y.test.tsx` |
| 2.4.3 Focus order | A | automated | `web/e2e/busy-buttons.pw.ts` (Upload has the focus again after the code, and keeps it while it sends), `web/src/modules/console/files-view.test.tsx` (the count of entries takes it from Show more with the last page) |
| 3.3.1 Error identification | A | automated | `web/src/modules/console/files-view.a11y.test.tsx` (the typed path, name and mode errors are tied to their fields) |
| 4.1.2 Name, role, value | A | automated | `web/src/modules/console/files-view.a11y.test.tsx` (disabled menu items carry their reason) |
| 1.3.1 Info and relationships | A | automated | `web/src/modules/jobs/jobs-page.a11y.test.tsx` |
| 3.3.1 Error identification | A | automated | `web/src/modules/jobs/jobs-page.a11y.test.tsx` (the schedule, name, command and limit errors are tied to their fields) |
| 4.1.3 Status messages | AA | automated | `web/src/modules/jobs/jobs-page.a11y.test.tsx` (the schedule's next runs are a live region) |
| 1.3.1 Info and relationships | A | automated | `web/src/modules/backups/backups-page.a11y.test.tsx` |
| 1.4.10 Reflow | AA | automated | `web/e2e/m12-backups.pw.ts`, `web/e2e/m12-layout.pw.ts` (the plans, snapshots, restored copies and folder tables stack as cards at 375 px, no sideways scroll) |
| 2.1.1 Keyboard | A | automated | `web/e2e/m12-backups.pw.ts` (a repository set up, one set up again with the kit's password and location and a code, a plan added and run, and a failed run's error opened by keyboard alone), `web/e2e/m12-restore.pw.ts` (a copy restored, a restore in place with the code and the typed name, and one refused for want of superuser rights, whose list is read and whose box is ticked) |
| 2.4.3 Focus order | A | automated | `web/src/modules/backups/backups-page.test.tsx` (the runs take the focus and give it back), `web/src/modules/backups/snapshot-browser.test.tsx` (the opened folder takes it), `web/src/modules/backups/repo-setup.test.tsx` (the revealed password takes it; a password or location in error takes it; Set up again gets it back, and a heading takes it once that button is gone), `web/src/modules/backups/plan-form.test.tsx` (the first field in error takes it), `web/e2e/m12-restore.pw.ts` (the Restore button gets it back), `web/e2e/busy-buttons.pw.ts` (Show more keeps it while the next page loads or fails, and the text beside it takes it with the last one) |
| 3.3.1 Error identification | A | automated | `web/src/modules/backups/plan-form.test.tsx`, `web/src/modules/backups/repo-setup.test.tsx` (the plan's field errors, a wrong repository password and a refused location are tied to their fields), `web/src/modules/backups/restore-dialog.test.tsx` (a refused database name is tied to its field) |
| 4.1.2 Name, role, value | A | automated | `web/src/modules/backups/backups-page.a11y.test.tsx`, `web/src/modules/backups/restore-dialog.test.tsx` (the objects that need superuser rights stand in a named region that takes the focus, and the box that grants these rights is described by what they risk) |
| 4.1.3 Status messages | AA | automated | `web/src/modules/backups/backups-page.test.tsx` (a plan's last run is a status message), `web/src/modules/backups/plan-form.test.tsx` (the schedule's next runs are a live region), `web/src/modules/backups/restore-dialog.test.tsx` (a restore's progress and end are a status message; so is the line that reading the snapshot takes long, in a region that is there before it; a dump refused once more is read out once more) |
| 1.3.1 Info and relationships | A | automated | `web/src/modules/databases/databases-page.a11y.test.tsx` |
| 1.4.10 Reflow | AA | automated | `web/e2e/m12-databases.pw.ts`, `web/e2e/m12-layout.pw.ts` (the instances, kept volumes, databases and users tables stack as cards at 375 px, no sideways scroll) |
| 2.1.1 Keyboard | A | automated | `web/e2e/m12-databases.pw.ts` (an instance created, a user added, a password reset, a database dropped and an instance removed by keyboard alone) |
| 2.4.3 Focus order | A | automated | `web/e2e/m12-databases.pw.ts` (the button that opened a dialog gets the focus back, or the page's heading when the button is gone), `web/src/modules/databases/databases-page.test.tsx` (the first field in error takes it; Escape closes the dialog above the sheet and not the sheet), `web/e2e/busy-buttons.pw.ts` (Reveal has it again when no code is given; Retry keeps it while the list is read again, and the heading takes it once the list is there) |
| 3.3.1 Error identification | A | automated | `web/src/modules/databases/databases-page.test.tsx` (name, port and memory errors, the host's refusals included, are tied to their fields) |
| 4.1.2 Name, role, value | A | automated | `web/src/modules/databases/databases-page.a11y.test.tsx`, `web/src/modules/databases/databases-page.test.tsx` (a superuser and a temporary user are marked in words) |
| 1.3.1 Info and relationships | A | automated | `web/src/modules/stacks/stacks-page.a11y.test.tsx` |
| 1.4.10 Reflow | AA | automated | `web/e2e/m12-stacks.pw.ts`, `web/e2e/m12-layout.pw.ts` (the stacks, deploy history and refused keys tables stack as cards at 375 px, no sideways scroll) |
| 2.1.1 Keyboard | A | automated | `web/e2e/m12-stacks.pw.ts` (a stack added up to its first deploy, and one deployed, checked, trusted, given secrets and a new key, edited and deleted, by keyboard alone) |
| 2.4.3 Focus order | A | automated | `web/e2e/m12-stacks.pw.ts` (Check now keeps the focus while it runs; the button that opened a dialog gets it back, also after the steps that add a stack, or the sheet's title or the page's heading when the button is gone), `web/src/modules/stacks/stacks-page.test.tsx` (the first field in error takes it; so does the list of commits once all are shown) |
| 3.3.1 Error identification | A | automated | `web/src/modules/stacks/stacks-page.test.tsx`, `web/src/modules/stacks/create-flow.test.tsx` (the errors of a new stack, an edit and the secrets, the host's refusals included, are tied to their fields) |
| 4.1.2 Name, role, value | A | automated | `web/src/modules/stacks/stacks-page.a11y.test.tsx` |
| 4.1.3 Status messages | AA | automated | `web/e2e/m12-stacks.pw.ts` (a running deploy is a status message in the sheet and in the row, in a region that is there before it), `web/src/modules/stacks/stacks-page.test.tsx` (so is a running check), `web/src/modules/stacks/create-flow.test.tsx` (so is a new stack's first fetch) |
| 1.3.1 Info and relationships | A | automated | `web/src/modules/docker/image-updates.a11y.test.tsx`, `web/src/modules/docker/registries.a11y.test.tsx` |
| 1.4.10 Reflow | AA | automated | `web/e2e/m12-docker-updates.pw.ts`, `web/e2e/m12-layout.pw.ts` (the containers and registry sign-ins tables stack as cards at 375 px, no sideways scroll), `web/e2e/registry-sign-in.pw.ts` (the chosen tab is in sight in a strip that is wider than the screen) |
| 2.1.1 Keyboard | A | automated | `web/e2e/m12-docker-updates.pw.ts` (the images checked, a project updated and an update window set by keyboard alone), `web/e2e/registry-sign-in.pw.ts` (a registry sign-in made in its tab and from an image, replaced and removed) |
| 2.4.3 Focus order | A | automated | `web/e2e/m12-docker-updates.pw.ts` (Check now keeps the focus while it runs, and takes it when an update removed its own button; the button that opened the window form gets it back), `web/src/modules/docker/image-updates-page.test.tsx` (the first field in error takes it; the name in the same row does when a sign-in took the offer away), `web/e2e/registry-sign-in.pw.ts` (the button that opened the sign-in form gets it back, or the one that adds a sign-in when the row is gone) |
| 3.3.1 Error identification | A | automated | `web/src/modules/docker/image-updates-page.test.tsx` (an update window under one hour is tied to its field), `web/src/modules/docker/registry-form.test.tsx` (so is what a registry or the host refuses of a sign-in) |
| 4.1.2 Name, role, value | A | automated | `web/src/modules/docker/image-updates.a11y.test.tsx`, `web/src/modules/docker/registries.a11y.test.tsx` |
| 4.1.3 Status messages | AA | automated | `web/src/modules/docker/image-updates-page.test.tsx` (a running check and a running update are status messages), `web/src/modules/docker/registry-form.test.tsx` (so is that a registry is being asked) |
| 1.3.1 Info and relationships | A | automated | `web/src/modules/tuning/tuning-page.a11y.test.tsx` |
| 3.3.1 Error identification | A | automated | `web/src/modules/tuning/tuning-page.a11y.test.tsx` (out-of-range values and swap sizes are tied to their fields) |
| 4.1.2 Name, role, value | A | automated | `web/src/modules/tuning/tuning-page.a11y.test.tsx` |
| 1.3.1 Info and relationships | A | automated | `web/src/modules/wireguard/wireguard.a11y.test.tsx` |
| 4.1.2 Name, role, value | A | automated | `web/src/modules/wireguard/wireguard.a11y.test.tsx` |

## Known issues

- 1.4.10 Reflow: at 320 px the "Planned changes" block scrolls sideways inside the change dialog. This is an exception WCAG 1.4.10 allows for content that needs two-dimensional layout, and the browser pass accepts it by design. The page and the rest of the dialog do not scroll sideways.

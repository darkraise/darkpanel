# Design language

The standard every Darkpanel screen follows. [ADR 0017](../adr/0017-design-language.md)
records why the look is fixed and how it is enforced.

## Principles

- Show state; do not describe it.
- A number with a limit is a gauge or a bar.
- A state is a dot or icon with a short label, never colour alone.
- A count is a figure.
- A list of resources is a card grid, or a table with icons.
- Prose appears only where no picture fits, and then behind an info tip.

## Copy budget

- Write labels, not sentences.
- No single text node in a page or panel is longer than 90 characters. A longer
  explanation goes in an `InfoTip` or a dialog body.
- Buttons are verbs in sentence case: "Install Docker", not "Docker
  installation".
- Text that arrives at run time, such as a backend reason or an error message,
  renders through an `InfoTip` or an alert's detail line, because no static
  check can measure it.

## Visual vocabulary

Shared components live in `web/src/components/visual/`, one file per component,
each a named export. `status.ts` (the status type with its icon and colour maps)
and `figures.ts` (the percentage and label rule that `Gauge` and `UsageBar`
share) are helpers, not components. `status` is always `"ok" | "warn" | "error" | "info" |
"off"`. Each status has its own lucide icon: `CircleCheck`, `TriangleAlert`,
`CircleX`, `Info` and `CircleMinus`.

| Component | Purpose | Props |
|---|---|---|
| `StatusDot` | A state as an icon, named for screen readers | `status`, `label` |
| `StatusPill` | A state as an icon and a visible label; `live` announces changes | `status`, `label`, `icon?`, `live?` |
| `StatTile` | A summary figure with an icon and caption | `icon`, `figure`, `caption`, `children?` |
| `Gauge` | A radial view of a value against its limit, in the warning colour above 90 % | `value`, `max`, `label`, `unit?`, `titled?` where the card around it has the name already, `full?` where the share alone does not say whether to warn, as with swap |
| `UsageBar` | A segmented bar showing used of total, with the figures, in the warning colour above 90 % | `used`, `total`, `label`, `unit?`, `progress?` where the total is an aim and no limit |
| `StatusDonut` | The share of each state, such as Docker containers or rollout outcomes | `segments: {status, label, value}[]`, `label` |
| `DayStrip` | A bar for each day in UTC that tells days up, with downtime, not measured and paused apart by height and colour; its name counts them | `days: {day, up, down, unmeasured, paused}[]`, `label` |
| `ResourceCard` | One resource: icon tile, title, status, figures, actions | `icon`, `title`, `status`, `figures?`, `actions?`, `children?` |
| `Stepper` | The progress of a change: `ChangeDialog`, the change page, reboot and Docker install | `steps: {id, label}[]`, `current`, `failed?`, `done?` |
| `InfoTip` | Explanation behind an info button; opens on hover, keyboard focus or tap | `label`, `icon?`, `children` |
| `SectionHeader` | The one header: of a page with `level={1}` (an `h1`), else of a section or of a page of a host (an `h2`) | `icon?`, `title`, `status?`, `description?`, `breadcrumbs?: {label, to}[]`, `actions?`, `level?` |
| `Empty` | The state without content: an icon, one line and one action; `heading` is a hidden `h2` for a page that has none | `icon`, `title`, `description?`, `action?`, `heading?` |
| `NotInstalled` | `Empty` in place of the page of a program that the host lacks, such as "Tailscale is not installed" | `icon`, `name`, `description?`, `action?`, `heading?` |
| `ModuleIcon` | The icon of a module or resource kind; `dimmed` marks an unavailable module | `module`, `dimmed?` |
| `Attention` | What needs attention on a host, each a link to where it is dealt with, from `useNeeds` (`web/src/lib/needs.ts`); one calm line when nothing does | the answer of `useNeeds`, `reads` |
| `Fact` | A labelled value as an outline badge; `secret` keeps the value out of `aria-label`, `to` makes it a link | `label`, `value`, `mono?`, `secret?`, `to?` |
| `SkeletonTiles` | The loading state of a row of tiles | `count`, `label?` |

`PageNotFound` (`web/src/components/page-not-found.tsx`) stands in place of a
page, a host or anything else that its address names and that is not there: an
icon, one line and one button that leads on.

`Empty` and `NotInstalled` share `empty.tsx`. A status pill beside a missing
program says "Not installed", never "Not available".

Figures (counts, sizes, percentages, versions) are set in the tabular
monospace face, so columns of numbers line up.

## Layout

- Each page starts with a header carrying an icon, the title and the page's
  status. A row of tiles summarises the page, and detail follows below.
- Tiles flow on a 12-column grid: 4 per row at 1440 px, 2 at 768 px and 1 at
  375 px.
- What needs attention comes before what is merely true: security updates, open
  findings, failed backups and jobs, unhealthy containers and alerts stand above
  the gauges, and nowhere is all called well while something could not be asked,
  such as a module that is on and does not work.
- A tile that sums up a page leads to it by its title (`to`).
- No page scrolls horizontally at 375 × 812.

## Navigation

- `Frame` (`web/src/components/frame.tsx`) is the sidebar, the top bar and, on a
  phone, the drawer. The drawer closes when a page is chosen.
- The search lists the pages of the navigation. Each row names its host or its
  group, so no two look alike. A new page gets the words that people look for on
  it in `WORDS` of `web/src/shell.tsx`.
- A name that opens something is underlined: `TEXT_LINK` on a link, `OpenButton`
  where it opens a sheet (`web/src/components/text-link.tsx`).
- The way back from a page below another one is `breadcrumbs` of its header.

## Forms and changes

- What a row menu takes away is its last item, a `DeleteItem`
  (`web/src/components/delete-item.tsx`): after a separator and in the destructive
  colour.
- A form in a dialog is a `FormDialog` (`web/src/components/form-frame.tsx`). Its
  title and its buttons stay in sight while the fields scroll. Its buttons are
  Cancel and "Review change", and it asks "Discard your changes?" before it
  throws away what was typed, during the review too. Keep it mounted and `hidden`
  while its change is reviewed.
- A button that sends a form is never grey for want of a value. The field says
  what is missing, or `missing` of `FormDialog` does: "Enter a name" for an empty
  name, the rule only for a wrong one. A limit stands under its field beforehand,
  as `note`. An error of one sentence has no full stop. `FormDialog` leads to the
  first wrong field.
- A form that stands in a page says it with `Missing`
  (`web/src/components/missing.tsx`) above its button, once that was pressed.
- Fields come from `web/src/components/form-dialog.tsx`: `TextField`, `Picker`,
  `Segments` for two to four short choices in sight, `Ticks` and `CheckField`. No
  page uses the browser's own `select`.
- `ChangeDialog` reviews and applies a change. Its first button is Back where a
  form stands behind it, else Cancel. Its second is Apply, or the red verb of an
  action that takes something away (`web/src/lib/change-verb.ts`);
  `applyLabel` and `destructive` of its target override both.
- In a row's menu the item that takes something away is the last one, a
  `DeleteItem` (`web/src/components/delete-item.tsx`). An item that does not fit
  the state of its row is left out; one that can never work stays, with the reason.
- A plan line that warns has the op `!` (`core.DiffWarning`). It is shown first,
  with an icon, and alone has the warning colour.
- A change that somebody has to confirm at its end (`revertible`) says while it runs
  that the dialog has to stay open; every other one can be closed.
- A secret that is shown once closes by its button or the X alone, not by Escape
  or a press beside the dialog.
- A change that went through is told by `toast.success`.
- An action is named in words by `useActionTitle`
  (`web/src/lib/use-action-title.ts`), its id at most beside them. A new action
  needs a line in `web/src/lib/action-titles.ts`.

## Colour and tokens

- Use kit tokens only. No colour literal (`#hex`, `rgb(`, `hsl(`, `oklch(`)
  appears in `web/src` outside `web/src/theme.config.ts`.
- Status uses the status token pairs, such as `text-success-text` and
  `bg-warning-subtle`. The accent is reserved for primary actions and
  selection.
- The look is fixed: style `glass`, preset `darkpanel`, density `compact`.
  The theme switcher offers only mode (default dark) and accent colour.

### The darkpanel preset

`darkpanel` is the kit's Glass "Mica Desk" preset (darkraise-ui 7.2.3), defined
in `web/src/theme.config.ts`, with five changes:

| Setting | Mica Desk | darkpanel | Why |
|---|---|---|---|
| `signalColor` | default | `violet` | marks that must not read as the blue accent stay distinct from the info status |
| `font` | Inter | `hanken-grotesk` | Darkpanel's face, shipped by the kit |
| `density` | default | `compact` | an operations panel shows more rows per screen |
| `fieldBorder` | `underline` | `box` | the underline left a field's boundary at 1.00:1, under the 3:1 that WCAG 1.4.11 asks for |
| `dialogFill`, light | the popover at 0.4 | the popover at 0.9 | the scrim shone through as a flat grey that looked disabled |

All other axes, signatures and tokens are Mica Desk's: blue accent, zinc
surfaces, no accent tint, `subtle` radius, `inset` shell, pill navigation
selection and underline tabs. Status colours come from the kit's colour engine,
which solves their lightness for contrast in both modes.
`web/src/styles/globals.css` corrects three tokens of the kit: the accent fill and the
input border for contrast, and `--border` in light mode, which frames tables and
facts.

`web/public/theme-init.js` paints this look before React mounts. Once per
browser (marker key `darkpanel-theme-v2`) it removes every stored `theme-*` key
except `theme-accent`.

## States

- **Loading:** a skeleton shaped like the content.
- **Empty:** an icon, one line and one action (`Empty`).
- **Error:** an inline alert that names what could not be loaded, with the reason and
  the button Retry: `ReadState` (`web/src/components/section.tsx`).

## Accessibility

- Every graphic carries its value as text: `role="img"` with an `aria-label`
  such as "Memory: 6.2 of 8 GiB (78%)", or the kit's `ChartContainer
  description`.
- A status change announces through a live region (`StatusPill live`).
- Text keeps 4.5:1 contrast and graphics 3:1 on the glass surfaces, in both
  modes.
- Every flow works by keyboard alone.

## Enforcement

Two Vitest guards in `web/src/test/design-guards.test.ts` enforce the rules:

- **Colour:** no colour literal in `web/src/**/*.{ts,tsx,css}` except
  `theme.config.ts` and test files (`*.test.*`).
- **Copy:** in any `.tsx` file, no JSX text, no literal or template literal in
  a JSX child expression, and no literal string passed to a `title`,
  `description`, `label` or `caption` prop, may be longer than 90 characters,
  on any element. Text inside `InfoTip`, `Dialog*`, `AlertDialog*` and
  `Sheet*` elements is exempt. A template literal is measured by its static
  parts.

A text that must exceed the budget goes in `web/src/test/copy-allowlist.ts`,
with a reason for each entry.

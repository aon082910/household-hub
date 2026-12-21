# Household Hub design rules

Read this before you change `internal/web/ui/style.css`, `display.css`, the HTML files or the markup the `ui/*.js` files build. It is short on purpose. If a change needs something this file does not cover, add the rule here first, then build it.

## Reference

**Monarch Money** (monarch.com, the household budgeting app). Monarch is the best-known app for a family's money and bills, and Household Hub does that job plus the family calendar and chores. Values below come from monarch.com (read 2026-12-20: brand orange `#f35b16`, text `#22201d`, lines `#e4e1de`, 12px cards with a soft shadow, pill buttons). Household Hub should feel like that:

- A warm off-white page. On it, white cards with 12px corners, no hard line, and a soft shadow.
- A white sidebar on the left with the household name at the top. Plain rows; the current one has a soft orange fill and orange text.
- Money in large, plain numbers. Income green, spending in the text color, "over" red.
- Pill buttons. The main one is filled orange; the rest are white with a thin line.
- Status as soft pills (pale fill, dark text of the same color).
- Calm and warm, not techy: few lines, lots of white.
- A dark theme that follows the system.

What we change on purpose:

- Monarch's fonts (ABC Oracle, ABC Otto) are not used: system fonts only.
- Monarch's orange `#f35b16` is too light for white text and small orange text. The filled button uses `#c2410c` and orange text uses `#b8430b` in the light theme. The bright orange stays for bars and the calendar's bill marks, with dark text (`#1c1b19`) where text sits on it.
- The phone menu stays at the bottom of the screen (white bar), as before.
- No Monarch logo or wording. Household Hub keeps its own icon and name.

## Colors

| Token | Light | Dark | Use |
|---|---|---|---|
| `--bg` | `#f6f4f0` | `#171614` | Page. |
| `--card` | `#ffffff` | `#232220` | Cards, sheets, sidebar. |
| `--soft` | `#f6f4f0` | `#2d2b28` | Hover, quiet fills, inputs on cards. |
| `--line` | `#e4e1de` | `#3a3835` | Lines and rules. |
| `--control` | `#8a857f` | `#77726c` | Lines around inputs. 3:1 or more. |
| `--ink` | `#22201d` | `#ece9e4` | Text. |
| `--mute` | `#6e6a65` | `#a39e98` | Labels, meta. |
| `--nav` / `--nav-ink` | `#ffffff` / `#22201d` | `#1c1b19` / `#ece9e4` | Sidebar. |
| `--nav-on` / `--nav-on-ink` | `#fdede4` / `#b8430b` | `#3a2418` / `#ff7a3d` | Current sidebar row. |
| `--accent` | `#c2410c` | `#f35b16` | Main button fill, today, links on fills. |
| `--accent-ink` | `#ffffff` | `#1c1b19` | Text on `--accent`. |
| `--accent-text` | `#b8430b` | `#ff7a3d` | Orange text and links. |
| `--brand` | `#f35b16` | `#f35b16` | Bars and marks without text. |
| `--good` / `--good-soft` | `#1f7a46` / `#e3f4ea` | `#6ccf97` / `#1d3527` | Income, paid, done. |
| `--warn` / `--warn-soft` | `#9a6000` / `#fdf1d9` | `#f2b65a` / `#3b2e14` | Due soon. |
| `--bad` / `--bad-soft` | `#c0392b` / `#fbe5e2` | `#ff8a7a` / `#3d1f1b` | Overdue, over budget. |
| `--bill` | `#f35b16` | `#ff7a3d` | Bill marks on the calendar. Text on it is `#1c1b19` (5:1), never white. |
| `--shadow` | `0 4px 6px -1px rgba(34,32,29,.075), 0 2px 4px -2px rgba(34,32,29,.075)` | `none` | Cards. |

People and category colors are data the household picks; they stay as they are.

## Fonts

- `system-ui, -apple-system, "Segoe UI", Roboto, "Helvetica Neue", Arial, sans-serif`, 15px, line height 1.45.
- Weights: 400 text, 500 buttons and sidebar, 600 titles and money.
- Page title 26px 600. Card title 17px 600. Small section labels 13px 500 `--mute`, sentence case (no capitals, no letter spacing).
- Money: tabular numbers. Big figures 24px 600.

## Spacing and shape

- Base unit 4px. Cards 20px padding; 16px gaps.
- Corners: 999px buttons and pills; 8px inputs and sidebar rows; 12px cards; 16px sheets (dialogs).
- Shadow `--shadow` on cards; dialogs `0 10px 40px rgba(0,0,0,.25)`.
- Sidebar 220px wide.

## Panels

- `.card` and `.stat`: `--card`, no line, 12px corners, `--shadow`. In the dark theme they get a 1px `--line` instead of the shadow.
- `.stat`: label 13px `--mute`, the figure under it 24px 600.

## Tables

- No stripes. A 1px `--line` under each row. Clickable rows hover `--soft`.
- Header: 13px 500 `--mute`, sentence case.

## Forms and buttons

- Inputs: `--card`, 1px `--control`, 8px corners. Focus: 2px `--accent` outline.
- Labels: 13px 500 `--mute` above the field.
- Default button: pill, `--card`, 1px `--line`, `--ink` text, weight 500. Hover: `--soft`.
- `.primary`: `--accent` fill, `--accent-ink` text.
- `.danger`: `--bad` text.
- Tabs (`.tabs`): pills; the current one `--ink` fill with `--card` text.

## Tags

- `.pill`: 999px corners, 12px 500. Default `--soft` with `--ink`; `.good`, `.warn`, `.bad` use the soft fill with the strong text.
- `.badge` (alerts count): `--bad` fill, white text.

## Wall display (`display.html`)

- Always dark (it hangs on a wall): the dark tokens above, 18px text, 12px day boxes, today outlined in `--brand`.

## Words in the UI

- Sentence case everywhere ("Bills due (30 days)", "Shared costs"). Money as `$1,650.00`.

## Do not

- Do not load fonts or scripts from outside.
- Do not put white text on `#f35b16`.
- Do not use capitals with letter spacing for labels.
- Do not hard-code colors in rules; use the tokens (people and category colors excepted).

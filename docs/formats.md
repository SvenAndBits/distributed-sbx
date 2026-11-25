# Formats

Configure date, time and number formats in **Settings → Formats**. The choice applies to the dates,
times and numbers on hub screens. Text stays English.

The formats are stored in the desktop app's local storage, separately for every hub profile. They
are not stored on the hub.

## Options

| Setting | Options                                                        |
| ------- | -------------------------------------------------------------- |
| Date    | System, `DD.MM.YYYY`, `DD/MM/YYYY`, `MM/DD/YYYY`, `YYYY-MM-DD` |
| Time    | System, 24-hour, 12-hour                                       |
| Numbers | System, `1,234.5`, `1.234,5`, `1 234,5`, `1’234.5`             |

**System** uses the browser's locale, with Latin digits and the Gregorian calendar. In the desktop
app that is the operating system's locale. Each System option shows the format it resolves to.

## Table columns

Date columns, such as file listings, keep a fixed shape so the rows line up: `06 Sep 14:12` within
the current year and `06 Sep 2025` before it. The month is always the English short name and the
date order setting does not apply. The time setting does: on a 12-hour clock the column shows `06
Sep 02:12 PM`. The full date and time is in the cell's tooltip.

## Preview

The Preview card below the settings formats sample values with the current choice: a full date and
time, a table column, a number and a file size.

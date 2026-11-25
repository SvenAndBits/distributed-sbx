# Keyboard shortcuts

Configure bindings in **Settings → Keyboard shortcuts**. Shortcuts invoke existing hub controls;
topic actions use the same availability checks and confirmations as their menus.

## Defaults

`Mod` is Command on macOS and Ctrl on Windows and Linux.

| Control      | Shortcut      | Where it runs                 |
| ------------ | ------------- | ----------------------------- |
| Settings     | `Mod+,`       | Hub controls                  |
| New topic    | `Mod+Shift+Y` | Topics screen                 |
| Rename topic | `F2`          | Selected topic's row          |
| Save file    | `Mod+S`       | Writable file pane and editor |

The other screen, topic, pane and file controls start unbound. The theme shortcut opens the existing
theme menu.

## Change a binding

Choose a group, click the binding beside a control, and press the new combination. **Save shortcut**
applies it. **Remove** leaves that control unbound; **Reset all** restores every default after
showing the changed bindings. Escape cancels recording and Tab moves between the dialog's controls.

Bindings can use Ctrl/Command with a letter or supported punctuation, optionally Shift with a
letter, or Ctrl/Command with F2–F24, optionally Shift. Plain F2 is also supported. Native browser
and editing shortcuts are reserved; unsupported or conflicting bindings display an error. Remove the
existing binding before assigning that combination to another control.

Menu hints and control tooltips display the current binding. A selected-pane binding applies to the
selected tab, not another tab whose context menu is open.

## Keyboard ownership

Hub shortcuts leave terminal input, embedded browser pages and text fields alone. Saving is the
exception inside the writable file editor. Dialogs, menus and pickers keep their own keys while
open. Composition input and held-key repeats do not trigger shortcuts.

Pane shortcuts run from the pane tabs. Rename runs from the selected topic's row. Actions that are
unavailable in the corresponding control do not run through a shortcut either. Restart, recreate and
image changes are available on every topic.

Bindings are stored in the current browser profile and origin, or the desktop app's profile. They
are not shared through hubd. Other windows on the same profile and origin receive binding changes.
If stored preferences cannot be read, shortcuts are disabled and the error is shown. **Reset all**
is the explicit recovery action; ordinary edits do not overwrite unreadable preferences.

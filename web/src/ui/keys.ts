/**
 * The chords the Keys menu on the tab bar types for the operator.
 *
 * Two operators need this. One is in a browser tab, where Ctrl+W closes the
 * tab before the terminal ever sees it. The other is on a phone, whose
 * keyboard has no Ctrl and no Esc at all, in front of a harness that asks for
 * both. Nothing a keyboard already types cleanly is in the list: the menu is
 * for the keys that cannot arrive, not a second keyboard.
 *
 * The list is fixed. A harness that wants a chord not here gets a row in this
 * table, not a preference.
 */

export interface Key {
  /** What the row says, the way a keyboard would name it. */
  chord: string
  /** What the chord usually does, for the operator who does not know the byte. */
  means: string
  /** What goes down the socket, exactly as a keyboard would have sent it. */
  bytes: string
}

const ESC = '\x1b'

/** Ctrl and a letter: the letter's position in the alphabet. */
function ctrl(letter: string, means: string): Key {
  return { chord: `Ctrl+${letter}`, means, bytes: String.fromCharCode(letter.charCodeAt(0) - 64) }
}

/** The menu, one array per group; a rule is drawn between groups. */
export const KEYS: readonly (readonly Key[])[] = [
  [
    ctrl('C', 'interrupt'),
    ctrl('D', 'end of input'),
    ctrl('Z', 'suspend'),
    { chord: 'Ctrl+\\', means: 'quit', bytes: '\x1c' },
  ],
  [
    ctrl('A', 'start of line'),
    ctrl('E', 'end of line'),
    ctrl('K', 'cut to end'),
    ctrl('U', 'clear line'),
    ctrl('W', 'delete word'),
    ctrl('L', 'clear screen'),
    ctrl('R', 'search history'),
  ],
  [ctrl('S', 'pause output'), ctrl('Q', 'resume output')],
  [
    { chord: 'Esc', means: 'escape', bytes: ESC },
    { chord: 'Tab', means: 'complete', bytes: '\t' },
    { chord: 'Shift+Tab', means: 'back', bytes: `${ESC}[Z` },
  ],
  // What nano binds them to, because nano is where an operator meets them; a
  // shell reads both as something else.
  [ctrl('O', 'write out, in nano'), ctrl('X', 'exit, in nano')],
]

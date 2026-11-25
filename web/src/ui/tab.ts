/**
 * The app's tab shape: the selected tab carries the accent rule on the list's
 * own border. Worn by the topic view's panes, the SSH dialog and the GitHub
 * dialog, which is why it lives here rather than in any one of them.
 *
 * Base UI announces the selection with `aria-selected` and marks a disabled tab
 * with `data-disabled`. It sets neither `data-selected` nor the native
 * `disabled` attribute — a tab is `focusableWhenDisabled`, so `useButton` gives
 * it `aria-disabled` instead — so those are the two variants that match.
 */
export const TAB =
  '-mb-px cursor-pointer border-0 border-b-2 border-transparent bg-transparent px-2.5 py-1.5 text-xs text-ink-3 aria-selected:border-accent aria-selected:text-ink data-disabled:cursor-default data-disabled:opacity-45'

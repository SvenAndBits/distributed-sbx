import { expect, type Locator } from '@playwright/test'

/**
 * Chooses one repository in the New topic dialog, by name.
 *
 * Through the filter, always. The list is folded to five and ranked —
 * favorites, then whatever is busiest — so which five are on it depends on
 * what the rest of the run has been doing, and a repository named here is one
 * the fold is entitled to hide. `check()` on a row that is not rendered waits
 * the full timeout and then says the element was not found, which reads as a
 * broken dialog rather than as a list that folded.
 *
 * `No project` is pinned and never folds away, so it is chosen directly.
 */
export async function chooseProject(box: Locator, repo: string): Promise<void> {
  // The box exists only once the list is crowded, which is once the account's
  // repositories have arrived — the fixture has more than the fold shows, so
  // it always comes. Waiting for it is waiting for the list; asking whether it
  // is there yet was a race the fold won on CI.
  const filter = box.getByRole('searchbox', { name: 'Filter Project' })
  await expect(filter).toBeVisible()
  await filter.fill(repo)

  const chosen = box.getByRole('radio', { name: repo, exact: true })
  await chosen.check()
  await expect(chosen).toBeChecked()

  // Left empty, so the dialog the caller is handed back is the whole list
  // again rather than one row and a search box somebody has to clear.
  await filter.fill('')
}

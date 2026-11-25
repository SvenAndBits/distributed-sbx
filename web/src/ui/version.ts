/**
 * Which build of the app this is, and whether the hub behind it is the same one.
 *
 * The app and hubd are two artifacts on two release schedules, installed by
 * hand on machines nobody upgrades at the same minute. They are built and
 * tested together and the wire protocol between them breaks freely — see
 * AGENTS.md — so a hub serving a bundle from another release is a real fault
 * with a symptom nobody would otherwise connect to its cause: a screen asking
 * for a route the daemon does not have.
 */

/**
 * Stamped by `vite.config.ts` at build time, the way `-X main.version` stamps
 * the daemons. Declared here rather than in a `.d.ts` because this is the only
 * module that reads it, and a global declared for the whole app is a global
 * anything can start reading.
 */
declare const __VERSION__: string

/** What this bundle is. */
export const appVersion: string = __VERSION__

/**
 * Whether the hub that said `hubd` is a different build from this app.
 *
 * Exact comparison, no semver parsing. Both numbers come from one tag on one
 * repository, so anything but equality is a mismatch — and a parser would have
 * to rule on what `7.0.1-3-gdeadbee-dirty` means against `7.0.1`, which is a
 * question no operator has and a wrong answer nobody would see.
 *
 * A hub that has not answered has no version to pass, which is why this takes a
 * string rather than the app's optional one: nothing is asked, and nothing is
 * shown, until the hub has said what it is. A triangle on first paint that
 * vanishes a moment later is a lie the operator has already read.
 */
export function mismatched(hubd: string): boolean {
  return hubd !== appVersion
}

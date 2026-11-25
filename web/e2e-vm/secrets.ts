/**
 * Credentials these suites hold, in a shape that cannot be printed by accident.
 *
 * This exists because the same defect was fixed three times and came back
 * twice. Every instance was an assertion that quoted a live credential on the
 * one failure it was written to catch — a `toMatch` printing what it received,
 * a `not.toContain` printing the needle it was looking for — and every fix was
 * a fix to that one line. The next careless line was always one review away,
 * and the comment explaining the hazard sat four lines below the line that
 * committed it.
 *
 * So the values stop being strings. A `Secret` is not a `string`, so it cannot
 * be passed to `toContain`, interpolated into a template or compared with
 * `toBe` without the compiler objecting. Getting the value out means writing
 * `reveal()`, which is greppable, and which exists for the handful of callers
 * that genuinely have to hand a credential to a hub or write one to a file.
 * Whatever a machine prints is quoted through `Vault.redact` first.
 *
 * What is deliberately *not* claimed: this does not make a leak impossible. A
 * value that is never given to the vault is not redacted, and an emulator wraps
 * a long line so that a value straddling two rows is not a substring of the
 * text. It makes the careless case safe, which is the case that kept happening.
 */

/** The stand-in a redacted value leaves behind. */
const REDACTED = '«redacted»'

/**
 * One credential.
 *
 * The value is private and every inherited way of getting at it — string
 * coercion, template interpolation, `console.log`, `JSON.stringify`, vitest's
 * own diff printer — answers with the marker instead. `reveal()` is the only
 * way through, and it is named so that its call sites are a list somebody can
 * read.
 */
export class Secret {
  readonly #name: string
  readonly #value: string

  constructor(name: string, value: string) {
    this.#name = name
    this.#value = value
  }

  /** The value itself. For handing to a hub, a file or a guest — never to an assertion. */
  reveal(): string {
    return this.#value
  }

  /** What this is, for a message. The name, never the value. */
  get name(): string {
    return this.#name
  }

  toString(): string {
    return `${this.#name}=${REDACTED}`
  }

  toJSON(): string {
    return REDACTED
  }

  /** What `console.log` and vitest's own printer reach for. */
  [Symbol.for('nodejs.util.inspect.custom')](): string {
    return `${this.#name}=${REDACTED}`
  }
}

/**
 * Every credential a run holds, and the one thing that knows how to scrub text
 * of all of them.
 *
 * A vault rather than a list passed around, because the failure mode being
 * designed out is *forgetting one*. The suite that led to this redacted the
 * Anthropic key and not the GitHub token, which was equally real, was written
 * into a clone URL, and reached the same shell.
 */
export class Vault {
  readonly #held: Secret[] = []

  /**
   * Takes a credential the run needs, and refuses one that is not there.
   *
   * The refusal is here rather than at each fixture because a missing
   * credential and an empty one fail differently and confusingly later — an
   * empty string is a substring of everything, so a vault holding one would
   * redact every character of every message it ever touched.
   */
  keep(name: string, value: string): Secret {
    if (value === '') {
      throw new Error(`${name} is empty, and this suite cannot run without it`)
    }

    const secret = new Secret(name, value)
    this.#held.push(secret)

    return secret
  }

  /** The text with every credential this run holds replaced by the marker. */
  redact(text: string): string {
    return this.#held.reduce(
      (scrubbed, secret) => scrubbed.split(secret.reveal()).join(REDACTED),
      text,
    )
  }
}

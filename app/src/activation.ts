export const activationURL = 'distributed://activate'

/** OS input is an exact capability, never a URL to normalize or navigate to. */
export function isActivationURL(raw: unknown): boolean {
  return raw === activationURL
}

export type LaunchIntent = 'normal' | 'activate' | 'invalid'

/** Arguments after the executable (and, in development, the app entrypoint). */
export function activationLaunch(args: readonly string[]): LaunchIntent {
  const inputs = args.filter(
    (arg) => !arg.startsWith('--') || /(?:^|=)[a-z][a-z\d+.-]*:/i.test(arg),
  )
  if (inputs.length === 0) return 'normal'
  if (inputs.length === 1 && isActivationURL(inputs[0])) return 'activate'
  // The OS caller may supply extra URLs, malformed links, or navigation/auth data.
  return 'invalid'
}

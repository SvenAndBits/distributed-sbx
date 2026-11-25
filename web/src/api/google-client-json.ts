export const googleClientJSONLimit = 64 * 1024

export interface GoogleClientJSON {
  clientId: string
  clientSecret: string
  redirectURIs?: string[]
}

function record(value: unknown): value is Record<string, unknown> {
  return typeof value === 'object' && value !== null && !Array.isArray(value)
}

/** Only credentials and file metadata cross this boundary; Google endpoints stay fixed. */
export function parseGoogleClientJSON(text: string): GoogleClientJSON {
  // Defend the caller from oversized local documents, including multibyte text.
  if (new TextEncoder().encode(text).byteLength > googleClientJSONLimit)
    throw new Error('Choose an OAuth client JSON file no larger than 64 KiB.')
  let document: unknown
  try {
    document = JSON.parse(text)
  } catch {
    // JSON parser errors can quote the uploaded secret. Never expose their message.
    throw new Error('Could not parse JSON. Choose the downloaded Google OAuth client file.')
  }
  // Defend the caller from other Google credential document types.
  if (!record(document)) throw new Error('Choose a Google Web application OAuth client JSON file.')
  if (document.type === 'service_account')
    throw new Error(
      'Service-account keys are not supported. Choose a Web application OAuth client.',
    )
  if ('installed' in document)
    throw new Error(
      'Installed application clients are not supported. Choose a Web application OAuth client.',
    )
  if (!record(document.web))
    throw new Error('Choose a Google Web application OAuth client JSON file.')
  const web = document.web
  // Defend the caller from blank or non-string credentials and malformed metadata.
  if (typeof web.client_id !== 'string' || web.client_id.trim() === '')
    throw new Error('The OAuth client JSON needs a non-empty client ID string.')
  if (typeof web.client_secret !== 'string' || web.client_secret.trim() === '')
    throw new Error('The OAuth client JSON needs a non-empty client secret string.')
  if (
    web.redirect_uris !== undefined &&
    (!Array.isArray(web.redirect_uris) ||
      !web.redirect_uris.every((uri: unknown) => typeof uri === 'string' && uri.trim() !== ''))
  )
    throw new Error('The OAuth client JSON redirect URIs must be non-empty strings.')
  return {
    clientId: web.client_id,
    clientSecret: web.client_secret,
    redirectURIs: web.redirect_uris as string[] | undefined,
  }
}

export async function readGoogleClientJSON(file: File): Promise<GoogleClientJSON> {
  // Check disk metadata before allocating or reading the file.
  if (file.size > googleClientJSONLimit)
    throw new Error('Choose an OAuth client JSON file no larger than 64 KiB.')
  let text: string
  try {
    text = await file.text()
  } catch {
    throw new Error('Could not read the OAuth client file. Choose it again.')
  }
  return parseGoogleClientJSON(text)
}

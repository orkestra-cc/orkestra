/**
 * The issuer of an otpauth:// provisioning URI: the name the authenticator
 * app shows for the entry, next to the account email. The backend derives it
 * per environment and installation, so the dialog can tell the person what
 * the new entry will be called. Null when the URI carries none.
 */
export const otpauthIssuer = (uri: string): string | null => {
  try {
    return new URL(uri).searchParams.get('issuer') || null;
  } catch {
    return null;
  }
};

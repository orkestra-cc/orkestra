import { describe, expect, it } from 'vitest';
import { otpauthIssuer } from './otpauth';

// The enrolment dialog names the entry the authenticator app will show, so a
// person enrolled with one email in several installations can rename it.
describe('otpauthIssuer', () => {
  it('reads the issuer parameter of the provisioning URI', () => {
    expect(
      otpauthIssuer(
        'otpauth://totp/Orkestra%20staging%20(staging.example.com):alice@example.com?algorithm=SHA1&digits=6&issuer=Orkestra+staging+%28staging.example.com%29&period=30&secret=ABC'
      )
    ).toBe('Orkestra staging (staging.example.com)');
  });

  it('returns null for a URI without an issuer or not a URI at all', () => {
    expect(otpauthIssuer('otpauth://totp/alice?secret=ABC')).toBeNull();
    expect(otpauthIssuer('not a uri')).toBeNull();
    expect(otpauthIssuer('')).toBeNull();
  });
});

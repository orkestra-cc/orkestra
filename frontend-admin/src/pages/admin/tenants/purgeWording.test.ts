import { describe, it, expect } from 'vitest';
import i18n from '../../../i18n';

// In Italian the purge toast was half English ("purged — chiave KMS
// distrutta") and the "purged" status read "rimosso", which says nothing
// of a purge and is close to "eliminato" (archived). The Italian console
// says "purge" as the repeat toast and the row actions already do.
describe('purge wording in Italian', () => {
  const it_ = (key: string, opts?: Record<string, string>) =>
    i18n.getFixedT('it')(key, opts);

  it('the success toast is all Italian, in the repeat toast pattern', () => {
    expect(it_('adminTenants.purgeModal.successToast', { name: 'Acme' })).toBe(
      'Purge di "Acme" eseguito: chiave KMS distrutta.'
    );
  });

  it('the purged status says purged', () => {
    expect(it_('adminTenants.table.statusPurged')).toBe('purgato');
  });
});

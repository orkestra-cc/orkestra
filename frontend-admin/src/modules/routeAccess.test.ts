import { describe, it, expect } from 'vitest';
import type { NavItem, NavRealm, RouteGroup } from 'store/api/navigationApi';
import type { ModuleManifest } from './types';
import {
  filterNavGroups,
  filterNavRealms,
  routePermissionsFor
} from './routeAccess';

// A synthetic catalog: the core ships no addon, so the helpers are tested
// against manifests of their own (the addons' real keys are pinned in
// addonRoutePermissions.test.ts).
const manifest = (
  name: string,
  routePermissions: Record<string, string[]>
): ModuleManifest => ({ name, routes: () => [], routePermissions });

const catalog: Record<string, ModuleManifest> = {
  crm: manifest('crm', {
    'crm/contacts': ['crm.contact.read'],
    'crm/contacts/:id': ['crm.contact.read'],
    'crm/organizations': ['crm.contact.read'],
    'crm/campaigns/new': ['crm.campaign.send'],
    'crm/campaigns/:id': ['crm.contact.read']
  }),
  forms: manifest('forms', {
    forms: ['forms.form.read'],
    'forms/inbox': ['forms.registration.manage'],
    'forms/event-sites': ['forms.event.admin', 'administrator']
  }),
  reports: manifest('reports', {
    reports: ['reports.definition.inspect']
  })
};

describe('routePermissionsFor', () => {
  it('finds the entry of a static path', () => {
    expect(routePermissionsFor('/forms/inbox', catalog)).toEqual([
      'forms.registration.manage'
    ]);
  });

  it('matches a dynamic segment', () => {
    expect(routePermissionsFor('/crm/contacts/abc', catalog)).toEqual([
      'crm.contact.read'
    ]);
  });

  it('prefers a static route over a dynamic one', () => {
    expect(routePermissionsFor('/crm/campaigns/new', catalog)).toEqual([
      'crm.campaign.send'
    ]);
  });

  it('ignores the query string and the hash of a link', () => {
    expect(routePermissionsFor('/crm/contacts?tab=x#top', catalog)).toEqual([
      'crm.contact.read'
    ]);
  });

  it('knows nothing of a path no manifest declares', () => {
    expect(routePermissionsFor('/user/profile', catalog)).toBeUndefined();
    expect(routePermissionsFor('/crm', catalog)).toBeUndefined();
  });
});

const item = (to: string, children?: NavItem[]): NavItem => ({
  name: to,
  to,
  children
});

describe('filterNavRealms / filterNavGroups', () => {
  // operator + org_owner holds the tenant keys, never the system ones.
  const orgOwner = new Set([
    'crm.contact.read',
    'forms.form.read',
    'calendar.event.read'
  ]);
  const canOpen = (perms: string[]) => perms.some(p => orgOwner.has(p));

  const realms: NavRealm[] = [
    {
      key: 'business',
      label: 'Business',
      sections: [
        {
          label: 'CRM',
          children: [
            item('/crm/contacts', [
              item('/crm/contacts'),
              item('/crm/organizations')
            ]),
            item('/reports')
          ]
        },
        { label: 'Reports', children: [item('/reports')] }
      ]
    },
    {
      key: 'personal',
      label: 'Personal',
      sections: [{ label: 'Me', children: [item('/user/profile')] }]
    }
  ];

  it('hides an item whose page the caller cannot open', () => {
    const out = filterNavRealms(realms, canOpen, catalog);
    const crm = out[0].sections[0].children.map(i => i.to);
    expect(crm).toEqual(['/crm/contacts']);
  });

  it('drops a section, then a realm, left without items', () => {
    const out = filterNavRealms(realms, canOpen, catalog);
    expect(out[0].sections.map(s => s.label)).toEqual(['CRM']);
    const none = filterNavRealms(realms, () => false, catalog);
    expect(none.map(r => r.key)).toEqual(['personal']);
  });

  it('keeps items no manifest guards (core pages)', () => {
    const out = filterNavRealms(realms, () => false, catalog);
    expect(out[0].sections[0].children[0].to).toBe('/user/profile');
  });

  it('hides a parent whose children are all hidden', () => {
    const groups: RouteGroup[] = [
      {
        label: 'Forms',
        children: [
          item('/forms', [item('/forms/event-sites'), item('/forms/inbox')])
        ]
      }
    ];
    expect(filterNavGroups(groups, canOpen, catalog)).toEqual([]);
  });

  it('keeps a parent and only the children the caller can open', () => {
    const groups: RouteGroup[] = [
      {
        label: 'Forms',
        children: [item('/forms', [item('/forms'), item('/forms/event-sites')])]
      }
    ];
    const out = filterNavGroups(groups, canOpen, catalog);
    expect(out[0].children[0].children!.map(i => i.to)).toEqual(['/forms']);
  });
});

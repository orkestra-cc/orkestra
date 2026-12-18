import { describe, it, expect, vi, beforeEach } from 'vitest';
import { screen, waitFor } from '@testing-library/react';
import { http, HttpResponse } from 'msw';
import { renderWithProviders } from 'test/render';
import { server } from 'test/server';
import type { NavItem, NavigationResponse } from 'store/api/navigationApi';
import { useRoleBasedNavigation } from './useRoleBasedNavigation';

// The menu rides on useAuth's permission helpers; mock the hook so the
// test is about the filter, not the session pipeline.
const mockedUseAuth = vi.fn();
vi.mock('hooks/auth/useAuthRTK', () => ({
  useAuth: () => mockedUseAuth()
}));

// A synthetic catalog: the core ships no addon (ADR-0006), so the hook is
// tested against manifests of its own.
vi.mock('modules', () => {
  const manifest = (
    name: string,
    routePermissions: Record<string, string[]>
  ) => ({
    name,
    routes: () => [],
    routePermissions
  });
  return {
    moduleCatalog: {
      crm: manifest('crm', {
        'crm/contacts': ['crm.contact.read'],
        'crm/consent-requests': ['crm.consent_request.read']
      }),
      forms: manifest('forms', {
        forms: ['forms.form.read'],
        'forms/event-sites': ['forms.event.admin', 'administrator']
      }),
      calendar: manifest('calendar', { calendar: ['calendar.event.read'] }),
      reports: manifest('reports', {
        reports: ['reports.definition.inspect', 'administrator']
      })
    }
  };
});

const asAuth = (permissions: string[]) =>
  mockedUseAuth.mockReturnValue({
    isAuthenticated: true,
    permissions,
    hasAnyPermission: (req: string[]) =>
      permissions.includes('*') || req.some(p => permissions.includes(p))
  });

const item = (to: string, children?: NavItem[]): NavItem => ({
  name: to,
  to,
  children
});

// What the backend sends an operator (MinRole "operator" lets CRM, Forms,
// Calendar and Report email through; it knows nothing of the org roles).
const navigation: NavigationResponse = {
  groups: [
    {
      label: 'Business',
      children: [item('/crm/contacts'), item('/reports')]
    }
  ],
  realms: [
    {
      key: 'business',
      label: 'Business',
      sections: [
        {
          label: 'CRM',
          children: [
            item('/crm/contacts', [
              item('/crm/contacts'),
              item('/crm/consent-requests')
            ]),
            item('/forms', [item('/forms'), item('/forms/event-sites')]),
            item('/calendar'),
            item('/reports')
          ]
        }
      ]
    },
    {
      key: 'personal',
      label: 'Personal',
      sections: [{ label: 'Me', children: [item('/user/profile')] }]
    }
  ],
  userRole: 'operator',
  cacheKey: 'k',
  expiresIn: 300
};

const links = (items: NavItem[]): string[] =>
  items.flatMap(i => [i.to as string, ...links(i.children ?? [])]);

const Probe = () => {
  const { realms, filteredNavigation, servedRealms, servedNavigation } =
    useRoleBasedNavigation();
  const v2 = realms.flatMap(r => r.sections.flatMap(s => links(s.children)));
  const v1 = filteredNavigation.flatMap(g => links(g.children));
  const servedV2 = servedRealms.flatMap(r =>
    r.sections.flatMap(s => links(s.children))
  );
  const servedV1 = servedNavigation.flatMap(g => links(g.children));
  return (
    <>
      <div data-testid="v2">{v2.join(' ')}</div>
      <div data-testid="v1">{v1.join(' ')}</div>
      <div data-testid="served-v2">{servedV2.join(' ')}</div>
      <div data-testid="served-v1">{servedV1.join(' ')}</div>
    </>
  );
};

const render = () =>
  renderWithProviders(<Probe />, {
    preloadedState: {
      auth: {
        user: null,
        isAuthenticated: true,
        isLoading: false,
        error: null,
        sessionExpiry: null,
        permissions: [],
        preferences: { theme: 'light', language: 'en', notifications: true },
        _isLoggingOut: false,
        accessToken: 'tok',
        tokenExpiry: null
      }
    }
  });

beforeEach(() => {
  mockedUseAuth.mockReset();
  server.use(http.get('*/v1/navigation', () => HttpResponse.json(navigation)));
});

describe('useRoleBasedNavigation', () => {
  it('shows an operator who is org_owner what their org role opens', async () => {
    asAuth([
      'crm.contact.read',
      'crm.consent_request.read',
      'forms.form.read',
      'calendar.event.read',
      'operator'
    ]);
    render();
    await waitFor(() =>
      expect(screen.getByTestId('v2').textContent).not.toBe('')
    );
    expect(screen.getByTestId('v2').textContent).toBe(
      '/crm/contacts /crm/contacts /crm/consent-requests /forms /forms /calendar /user/profile'
    );
    expect(screen.getByTestId('v1').textContent).toBe('/crm/contacts');
  });

  it('hides every module page from an operator with no org role', async () => {
    asAuth(['operator']);
    render();
    await waitFor(() =>
      expect(screen.getByTestId('v2').textContent).not.toBe('')
    );
    expect(screen.getByTestId('v2').textContent).toBe('/user/profile');
    expect(screen.getByTestId('v1').textContent).toBe('');
  });

  it('leaves the menu whole for super_admin', async () => {
    asAuth(['*', 'super_admin']);
    render();
    await waitFor(() =>
      expect(screen.getByTestId('v2').textContent).not.toBe('')
    );
    expect(screen.getByTestId('v2').textContent).toContain(
      '/forms/event-sites'
    );
    expect(screen.getByTestId('v2').textContent).toContain('/reports');
  });

  it('also returns the menu as served, before the page filter', async () => {
    asAuth(['operator']);
    render();
    await waitFor(() =>
      expect(screen.getByTestId('v2').textContent).not.toBe('')
    );
    expect(screen.getByTestId('served-v2').textContent).toBe(
      '/crm/contacts /crm/contacts /crm/consent-requests /forms /forms /forms/event-sites /calendar /reports /user/profile'
    );
    expect(screen.getByTestId('served-v1').textContent).toBe(
      '/crm/contacts /reports'
    );
  });
});

import { describe, it, expect, afterEach, vi } from 'vitest';
import { http, HttpResponse } from 'msw';
import { server } from 'test/server';
import { setupStore } from 'test/render';
import i18n from '../../i18n';
import { baseApi } from './baseApi';

vi.mock('react-toastify', () => ({
  toast: { error: vi.fn(), success: vi.fn(), info: vi.fn(), warn: vi.fn() }
}));

// The permission gate (RequirePermission, shared/middleware/auth.go)
// refuses with a 403 that carries no top-level `code`: detail
// "insufficient permissions" (or "tenant context required"), and
// errors[0].value "INSUFFICIENT_PERMISSIONS". Pages show `detail` as it
// comes, so a guest or a viewer read English on every Save, in Italian
// too. The console now puts its own sentence in `detail` for those two
// refusals, wherever the page reads it from.

const probeApi = baseApi.injectEndpoints({
  endpoints: builder => ({
    refusalProbe: builder.mutation<unknown, void>({
      query: () => ({ url: '/v1/crm/contacts', method: 'POST', body: {} })
    })
  }),
  overrideExisting: true
});

const gateRefusal = (message: string) =>
  HttpResponse.json(
    {
      status: 403,
      title: message,
      detail: message,
      type: 'about:blank',
      errors: [
        {
          message,
          location: 'require_permission',
          value: 'INSUFFICIENT_PERMISSIONS'
        }
      ]
    },
    { status: 403 }
  );

const refuseWith = async (answer: () => Response) => {
  server.use(http.post('*/v1/crm/contacts', answer));
  const store = setupStore();
  const res = (await store.dispatch(
    probeApi.endpoints.refusalProbe.initiate()
  )) as {
    error?: {
      status?: number;
      data?: {
        detail?: string;
        title?: string;
        code?: string;
        errors?: Array<{ message?: string; value?: string }>;
      };
    };
  };
  return res.error;
};

describe('the permission gate refusal is translated', () => {
  afterEach(async () => {
    await i18n.changeLanguage('en');
  });

  it('insufficient permissions, in English', async () => {
    const error = await refuseWith(() =>
      gateRefusal('insufficient permissions')
    );
    expect(error?.status).toBe(403);
    expect(error?.data?.detail).toBe(
      'You do not have the permission to do this here.'
    );
    expect(error?.data?.title).toBe(error?.data?.detail);
    expect(error?.data?.errors?.[0]?.message).toBe(error?.data?.detail);
    expect(error?.data?.errors?.[0]?.value).toBe('INSUFFICIENT_PERMISSIONS');
  });

  it('insufficient permissions, in Italian', async () => {
    await i18n.changeLanguage('it');
    const error = await refuseWith(() =>
      gateRefusal('insufficient permissions')
    );
    expect(error?.data?.detail).toBe('Non hai il permesso di farlo qui.');
  });

  it('tenant context required', async () => {
    const error = await refuseWith(() =>
      gateRefusal('tenant context required')
    );
    expect(error?.data?.detail).toBe(
      'This needs a workspace: you are not acting in any tenant.'
    );
  });

  it('leaves a coded refusal to its own translation', async () => {
    const error = await refuseWith(() =>
      HttpResponse.json(
        {
          status: 403,
          code: 'tenant.primary_owner_required',
          detail: 'insufficient permissions'
        },
        { status: 403 }
      )
    );
    expect(error?.data?.detail).toBe('insufficient permissions');
  });

  it('does not read a prototype member as a known refusal', async () => {
    const error = await refuseWith(() => gateRefusal('constructor'));
    expect(error?.data?.detail).toBe('constructor');
  });

  it('leaves any other uncoded 403 as it is', async () => {
    const error = await refuseWith(() => gateRefusal('something else'));
    expect(error?.data?.detail).toBe('something else');
  });
});

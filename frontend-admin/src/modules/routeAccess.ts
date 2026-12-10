import { matchPath } from 'react-router';
import type { NavItem, NavRealm, RouteGroup } from 'store/api/navigationApi';
import type { ModuleManifest } from './types';

/**
 * The permissions the page at `to` asks, from the manifests'
 * `routePermissions` — undefined when no manifest guards that path (core
 * pages: their menu items are already filtered by the backend). A static
 * route wins over a dynamic one, as in React Router.
 */
export const routePermissionsFor = (
  to: string,
  catalog: Record<string, ModuleManifest>
): string[] | undefined => {
  const pathname = to.split(/[?#]/)[0];
  let dynamic: string[] | undefined;
  for (const manifest of Object.values(catalog)) {
    for (const [path, perms] of Object.entries(
      manifest.routePermissions ?? {}
    )) {
      if (!matchPath({ path: `/${path}`, end: true }, pathname)) continue;
      if (!path.includes(':')) return perms;
      dynamic ??= perms;
    }
  }
  return dynamic;
};

type CanOpen = (permissions: string[]) => boolean;

const filterItems = (
  items: NavItem[],
  canOpen: CanOpen,
  catalog: Record<string, ModuleManifest>
): NavItem[] =>
  items.flatMap(item => {
    if (item.children?.length) {
      const children = filterItems(item.children, canOpen, catalog);
      return children.length ? [{ ...item, children }] : [];
    }
    const perms = item.to ? routePermissionsFor(item.to, catalog) : undefined;
    return !perms || canOpen(perms) ? [item] : [];
  });

/**
 * The v2 menu without the items whose page the caller cannot open: a
 * parent goes with its last child, a section with its last item, a realm
 * with its last section.
 */
export const filterNavRealms = (
  realms: NavRealm[],
  canOpen: CanOpen,
  catalog: Record<string, ModuleManifest>
): NavRealm[] =>
  realms.flatMap(realm => {
    const sections = realm.sections.flatMap(section => {
      const children = filterItems(section.children, canOpen, catalog);
      return children.length ? [{ ...section, children }] : [];
    });
    return sections.length ? [{ ...realm, sections }] : [];
  });

/** filterNavRealms for the v1 flat groups. */
export const filterNavGroups = (
  groups: RouteGroup[],
  canOpen: CanOpen,
  catalog: Record<string, ModuleManifest>
): RouteGroup[] =>
  groups.flatMap(group => {
    const children = filterItems(group.children, canOpen, catalog);
    return children.length ? [{ ...group, children }] : [];
  });

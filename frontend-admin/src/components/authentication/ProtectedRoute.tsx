import { Navigate, useLocation } from 'react-router';
import { useAuth } from 'hooks/auth/useAuthRTK';
import OrkestraLoader from 'components/common/OrkestraLoader';
import { DEFAULT_POST_LOGIN } from 'utils/returnTo';
import {
  ProtectedRouteProps,
  PublicRouteProps,
  WithAuthOptions
} from './types';

const ProtectedRoute = ({
  children,
  requireAuth = true,
  requiredPermissions = [],
  fallbackUrl = '/login',
  loadingComponent = null
}: ProtectedRouteProps) => {
  const location = useLocation();
  const {
    isAuthenticated,
    isLoading,
    hasPermission,
    hasAnyPermission,
    permissions,
    tenantPermissionsResolved,
    signedOut
  } = useAuth();

  // Debug logging removed to reduce console noise

  // Show loading state while checking authentication
  if (isLoading) {
    return loadingComponent || <OrkestraLoader />;
  }

  // Check if authentication is required
  if (requireAuth) {
    // Check if user is authenticated
    if (!isAuthenticated) {
      // Save the attempted location for redirect after login — unless the
      // user signed out on purpose: whoever signs in next may be someone
      // else, and this page may be one they cannot see.
      if (signedOut) {
        return <Navigate to={fallbackUrl} replace />;
      }
      return <Navigate to={fallbackUrl} state={{ from: location }} replace />;
    }

    // Check permissions if required
    if (requiredPermissions.length > 0) {
      const hasRequiredPermission = Array.isArray(requiredPermissions[0])
        ? hasAnyPermission(requiredPermissions.flat()) // If nested array, flatten and check any
        : (requiredPermissions as string[]).every(permission =>
            hasPermission(permission)
          ); // All permissions required

      // The permissions of the active org land a round trip after the
      // session (useTenantBootstrap → GET .../authz/me). Until they do, a
      // missing key means "not loaded yet": wait rather than refuse, or a
      // page opened from its address or reloaded sends to /errors/401 a
      // user whose tenant role grants it. What is already known (the
      // system role name, super_admin's *) may still grant at once.
      // The wait ends only through useTenantBootstrap, mounted by
      // MainLayout: a permission-guarded route must sit under MainLayout.
      if (!hasRequiredPermission && !tenantPermissionsResolved) {
        return loadingComponent || <OrkestraLoader />;
      }

      if (!hasRequiredPermission) {
        // Redirect to 401 (Unauthorized) page with context information
        console.warn(
          '❌ Access denied. Required permissions:',
          requiredPermissions,
          'User permissions:',
          permissions
        );
        return (
          <Navigate
            to="/errors/401"
            state={{
              from: location,
              requiredPermissions,
              userPermissions: permissions,
              accessDeniedReason: 'insufficient_permissions'
            }}
            replace
          />
        );
      }
    }
  }

  // If requireAuth is false, allow access regardless of auth status
  return <>{children}</>;
};

// Convenience component for public routes (redirect to dashboard if authenticated)
export const PublicRoute = ({
  children,
  redirectUrl = DEFAULT_POST_LOGIN
}: PublicRouteProps) => {
  const { isAuthenticated } = useAuth();

  if (isAuthenticated) {
    return <Navigate to={redirectUrl} replace />;
  }

  return <>{children}</>;
};

// Higher-order component for protecting routes
export const withAuth = <P extends object>(
  Component: React.ComponentType<P>,
  options: WithAuthOptions = {}
) => {
  return (props: P) => (
    <ProtectedRoute {...options}>
      <Component {...props} />
    </ProtectedRoute>
  );
};

export default ProtectedRoute;

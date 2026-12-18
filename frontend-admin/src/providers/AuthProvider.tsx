import React, {
  createContext,
  useContext,
  useEffect,
  useRef,
  ReactNode
} from 'react';
import { useNavigate, useLocation } from 'react-router';
import { useAuth } from 'hooks/auth/useAuthRTK';
import { setNavigateToLogin } from 'store/api/baseApi';
import { useAppDispatch } from 'store/hooks';
import { logout as logoutAction } from 'store/slices/authSlice';

interface AuthProviderProps {
  children: ReactNode;
}

type AuthStoreType = ReturnType<typeof useAuth>;

export const AuthContext = createContext<AuthStoreType | null>(null);

const AuthProvider: React.FC<AuthProviderProps> = ({ children }) => {
  const authStore = useAuth();
  const navigate = useNavigate();
  const location = useLocation();
  const dispatch = useAppDispatch();

  // Setup navigation callback for automatic redirects from API errors
  useEffect(() => {
    const navigateToLoginCallback = (currentPath?: string) => {
      // Clear any auth state
      dispatch(logoutAction());

      // Already on the login page: a second redirect has nothing to add and
      // would replace the page saved by the first with "/login". It comes
      // when a session ends: the sign-out cleanup resets the API cache, the
      // session check runs again and meets the same 401, and baseApi
      // redirects once more with the page the browser is on.
      if (location.pathname === '/login') {
        return;
      }

      // Navigate to login with the current path for redirect after login.
      //
      // `from` carries a router LOCATION, never a bare string. That is the
      // shape ProtectedRoute stores (`state: { from: location }`) and the
      // only shape `locationToReturnTo` accepts — a plain string is rejected
      // there on purpose, and returnTo.test.ts pins it. Passing the string
      // through gave the console two `state.from` shapes of which only one
      // survived the read, so every interceptor-driven redirect silently
      // lost its deep link and landed on DEFAULT_POST_LOGIN. One shape now.
      // The value is still sanitised on read by every consumer.
      navigate('/login', {
        state: {
          from: currentPath ? { pathname: currentPath } : location
        },
        replace: true
      });
    };

    setNavigateToLogin(navigateToLoginCallback);

    // Cleanup on unmount
    return () => setNavigateToLogin(() => {});
  }, [dispatch, navigate, location]);

  // Timeout to surface slow/unreachable auth checks. Reads the *current*
  // authStore via a ref — the mount-time closure would capture the initial
  // object whose isLoading field stays true forever, firing the warning
  // unconditionally after 3s.
  const authStoreRef = useRef(authStore);
  authStoreRef.current = authStore;

  useEffect(() => {
    const timeout = setTimeout(() => {
      const current = authStoreRef.current;
      if (current.isLoading) {
        console.warn(
          '🔐 Auth check timeout - enabling login buttons regardless of auth state'
        );
        console.warn('🔐 Current auth store state:', {
          isLoading: current.isLoading,
          isAuthenticated: current.isAuthenticated,
          error: current.error
        });
      }
    }, 3000);

    return () => clearTimeout(timeout);
  }, []);

  // Auth state logging removed - handled by useAuth hook

  return (
    <AuthContext.Provider value={authStore}>{children}</AuthContext.Provider>
  );
};

// Hook to use auth context (provides direct access to the store)
export const useAuthContext = (): AuthStoreType => {
  const store = useContext(AuthContext);
  if (!store) {
    throw new Error('useAuthContext must be used within AuthProvider');
  }
  return store;
};

// Convenience hooks for common auth operations
export const useAuthUser = () => {
  const store = useAuthContext();
  return store.user;
};

export const useIsAuthenticated = (): boolean => {
  const store = useAuthContext();
  return store.isAuthenticated;
};

export const useAuthActions = () => {
  const store = useAuthContext();
  return {
    login: store.login,
    logout: store.logout
  };
};

export default AuthProvider;

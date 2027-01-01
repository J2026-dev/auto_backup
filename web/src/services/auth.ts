import { AuthCheck, AuthCredentials, InitCredentials, AuthUser } from "@/types/api";
import { apiPost, readSession, endSession, ApiError } from "./http";

export const checkAuth = async (): Promise<AuthCheck> => {
  const data = await readSession().catch((error) => {
    if (error instanceof ApiError && error.status === 401) return { initialized: true, authenticated: false } as AuthCheck;
    throw error;
  });
  if (!data.user && data.username) {
    return { ...data, user: { username: data.username } };
  }
  return data;
};
export const initAdmin = (body: InitCredentials) => apiPost<AuthUser>("/api/auth/init", body);
export const login = (body: AuthCredentials) => apiPost<AuthUser>("/api/auth/login", body);
export const logout = () => apiPost<void>("/api/auth/logout").then(endSession);

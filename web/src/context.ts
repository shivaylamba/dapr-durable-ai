import { createContext, useContext } from 'react';
import type { ApiClient } from './api/client';
import type { AuthSession } from './auth/session';
import type { AppConfig } from './config';

export interface AppServices {
  config: AppConfig;
  session: AuthSession;
  api: ApiClient;
}

export const AppContext = createContext<AppServices | null>(null);

export function useApp(): AppServices {
  const services = useContext(AppContext);
  if (services === null) throw new Error('useApp must be used inside AppContext.Provider');
  return services;
}

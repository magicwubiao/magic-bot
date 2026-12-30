import { createContext, useContext } from "react";
import type { BotInfo, Me, User } from "./types";

export interface AppContextValue {
  me: Me;
  user: User | null;
  isAdmin: boolean;
  toast: (msg: string, isErr?: boolean) => void;
  navigate: (view: string) => void;
  bots: BotInfo[];
  loadBots: (force?: boolean) => Promise<BotInfo[]>;
  refreshMe: () => Promise<void>;
  logout: () => Promise<void>;
}

export const AppContext = createContext<AppContextValue | null>(null);

export function useApp(): AppContextValue {
  const ctx = useContext(AppContext);
  if (!ctx) throw new Error("AppContext is missing");
  return ctx;
}

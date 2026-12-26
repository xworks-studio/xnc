import { createContext } from "react";
import type { UserDTO } from "./types";

export interface Auth {
  user: UserDTO | null;
  login: (email: string, password: string) => Promise<void>;
  logout: () => void;
  updateUser: (user: UserDTO) => void;
}

export const AuthContext = createContext<Auth | null>(null);

export interface User {
  id: number;
  email: string;
  name: string;
  role: string;
  monthly_token_quota?: number;
  email_verified?: boolean;
  totp_enabled?: boolean;
}

export interface Me {
  authenticated: boolean;
  has_users?: boolean;
  open_registration?: boolean;
  version?: string;
  source?: string;
  user?: User | null;
  email_verified?: boolean;
  totp_enabled?: boolean;
  email_verification_required?: boolean;
}

export interface BotInfo {
  name: string;
  display_name?: string;
  model?: string;
  tools?: string[];
  default?: boolean;
  owner_id?: number;
  dynamic?: boolean;
}

export interface SsoInfo {
  enabled: boolean;
  label?: string;
  login_url?: string;
}

export interface AuthProviders {
  password: boolean;
  sso?: SsoInfo;
}

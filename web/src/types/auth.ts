// Auth and access control domain types
// ========== TOTP two-factor verification types ==========

// TOTP generate response
export interface TOTPGenerateResponse {
  secret: string
  qr_code: string
  backup_codes: string[]
}

// TOTP verify request
export interface TOTPVerifyRequest {
  code: string
  tmp_token?: string
}

// TOTP verify response
export interface TOTPVerifyResponse {
  token: string
  expires_at: number
  user_id: string
  username: string
  role: string
}

// TOTP enable/disable request
export interface TOTPCodeRequest {
  code: string
}

// Login response (extended with TOTP support)
export interface LoginResponse {
  token?: string
  expires_at?: number
  user_id: string
  username: string
  role?: string
  requires_totp: boolean
  tmp_token?: string
}

// User info (includes TOTP status)
export interface UserInfo {
  id: string
  username: string
  email?: string
  phone?: string
  department?: string
  role: string
  /** Permission points expanded from the role table (RBAC P1 note 5); empty array for ghost roles / store failures */
  permissions: string[]
  totp_enabled: boolean
  totp_setup_at?: string
}

// ========== Access control (RBAC P1 note 7) ==========

// Managed user list item (storage.User returned by GET /users, password never returned)
export interface ManagedUser {
  id: string
  username: string
  email?: string
  role: string
  totp_enabled: boolean
  created_at?: string
  updated_at?: string
}

// Role definition (storage.Role returned by GET /roles)
export interface RoleInfo {
  name: string
  permissions: string[]
  builtin?: boolean
}

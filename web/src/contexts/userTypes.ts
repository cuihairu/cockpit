import type { LoginResponse } from '@/types'

export interface User {
  id: string
  username: string
  email?: string
  phone?: string
  department?: string
  role: string
  /** Permission list expanded from /api/me; undefined = not yet loaded (checks always fail-closed) */
  permissions?: string[]
}

export interface UserContextType {
  user: User | null
  token: string | null
  /** /api/me finished (including failures) —— menus/route guards wait for it to be ready before rendering, avoiding flicker */
  permissionsReady: boolean
  login: (username: string, password: string) => Promise<LoginResponse>
  logout: () => void
  updateUser: (user: User) => void
}

export class TOTPRequiredError extends Error {
  public response: LoginResponse

  constructor(response: LoginResponse) {
    super('TOTP verification required')
    this.name = 'TOTPRequiredError'
    this.response = response
  }
}

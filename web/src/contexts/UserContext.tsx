import { useCallback, useEffect, useState, ReactNode } from 'react'
import { api } from '@/services/api'
import type { LoginResponse } from '@/types'
import { TOTPRequiredError, type User } from './userTypes'
import { UserContext } from './userContextValue'

const getStoredUser = (): User | null => {
  const storedToken = localStorage.getItem('token')
  const storedUsername = localStorage.getItem('username')
  const storedRole = localStorage.getItem('role')

  if (!storedToken || !storedUsername) {
    return null
  }

  return {
    id: localStorage.getItem('userId') || '',
    username: storedUsername,
    email: localStorage.getItem('email') || undefined,
    phone: localStorage.getItem('phone') || undefined,
    department: localStorage.getItem('department') || undefined,
    role: storedRole || 'user',
    // permissions is not persisted to localStorage (D7: fetched dynamically; role changes take effect on refresh)
  }
}

export const UserProvider = ({ children }: { children: ReactNode }) => {
  const [user, setUser] = useState<User | null>(() => getStoredUser())
  const [token, setToken] = useState<string | null>(() => localStorage.getItem('token'))
  // Ready without fetching when there is no token; with a token, wait for /api/me (used by menus/guards)
  const [permissionsReady, setPermissionsReady] = useState(() => !localStorage.getItem('token'))

  // On startup/token change, fetch /api/me to refresh the user profile and permission list
  // (failures stay silent: 401 redirects to login via the axios interceptor, other errors keep
  // permissions undefined, and the frontend judges fail-closed and prunes all - matching backend RBAC semantics)
  useEffect(() => {
    if (!token) return
    let cancelled = false
    api
      .getCurrentUser()
      .then((me) => {
        if (cancelled) return
        setUser((prev) =>
          prev
            ? { ...prev, ...me, permissions: me.permissions ?? [] }
            : { ...me, permissions: me.permissions ?? [] }
        )
      })
      .catch(() => {})
      .finally(() => {
        if (!cancelled) setPermissionsReady(true)
      })
    return () => {
      cancelled = true
    }
  }, [token])

  const login = async (username: string, password: string): Promise<LoginResponse> => {
    const res = await api.login(username, password)

    // If TOTP verification is required, throw the special error
    if (res.requires_totp) {
      throw new TOTPRequiredError(res)
    }

    const { token, user_id, username: userName } = res

    if (!token) {
      throw new Error('No token returned from login')
    }

    localStorage.setItem('token', token)
    localStorage.setItem('userId', user_id)
    localStorage.setItem('username', userName)
    localStorage.setItem('role', res.role || 'user')
    localStorage.removeItem('email')
    localStorage.removeItem('phone')
    localStorage.removeItem('department')

    setToken(token)
    setUser({
      id: user_id,
      username: userName,
      role: res.role || 'user',
    })

    // Fetch the permission list once right on login (do not wait for the startup effect - the one triggered by the token change)
    try {
      const me = await api.getCurrentUser()
      setUser((prev) => (prev ? { ...prev, ...me, permissions: me.permissions ?? [] } : prev))
    } catch {
      // Keep undefined on failure; the startup effect's fetch will fill it in
    }
    setPermissionsReady(true)

    return res
  }

  const logout = useCallback(() => {
    localStorage.removeItem('token')
    localStorage.removeItem('userId')
    localStorage.removeItem('username')
    localStorage.removeItem('email')
    localStorage.removeItem('phone')
    localStorage.removeItem('department')
    localStorage.removeItem('role')
    setToken(null)
    setUser(null)
    setPermissionsReady(true)
  }, [])

  const updateUser = useCallback((updatedUser: User) => {
    // Merge instead of wholesale replace: the caller (Profile sync/save) passes only id/username/
    // email/phone/department/role; a wholesale setUser replacement would wipe the permissions
    // loaded from /api/me to undefined - filterMenuRoutes treats undefined as fail-closed and
    // prunes everything, so the whole left menu disappears (production regression). Keep keys not mentioned.
    setUser((prev) => (prev ? { ...prev, ...updatedUser } : updatedUser))
    setOptionalStorage('email', updatedUser.email)
    setOptionalStorage('phone', updatedUser.phone)
    setOptionalStorage('department', updatedUser.department)
    localStorage.setItem('role', updatedUser.role)
  }, [])

  return (
    <UserContext.Provider value={{ user, token, permissionsReady, login, logout, updateUser }}>
      {children}
    </UserContext.Provider>
  )
}

const setOptionalStorage = (key: string, value?: string) => {
  if (value && value.trim() !== '') {
    localStorage.setItem(key, value)
    return
  }
  localStorage.removeItem(key)
}

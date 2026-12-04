import { permAll } from '@/utils/perm'
import { useUser } from '@/contexts/useUser'

// usePerm permission check hook (rbac-design.md P1 item 6): need is a single permission
// point or an AND array (e.g. ['dns:write','proxy:write']). When permissions are not loaded
// (undefined) it is always false —— fail-closed, consistent with the backend RBAC semantics.
export const usePerm = (need: string | string[]): boolean => {
  const { user } = useUser()
  const granted = user?.permissions
  if (!granted) return false
  return permAll(granted, need)
}

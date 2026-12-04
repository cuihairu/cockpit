// perm.ts frontend permission checks (rbac-design.md P1 note 6): mirrors the backend
// roleCovers implicit rules — within a resource write ⊇ read, admin ⊇ write.
// Checks always use the permissions from /api/me (D7 semantics: fetched dynamically,
// effective on refresh after role change), never role-string inference (ghost roles are fail-closed empty lists in the backend).

const actionRank: Record<string, number> = {
  read: 1,
  write: 2,
  admin: 3,
}

// permCovers single permission check: does the granted list cover need
export const permCovers = (granted: string[], need: string): boolean => {
  const needParts = need.split(':')
  if (needParts.length !== 2) return false
  const [needRes, needAct] = needParts
  const needRank = actionRank[needAct]
  if (!needRank) return false
  return granted.some((p) => {
    const parts = p.split(':')
    if (parts.length !== 2) return false
    const [res, act] = parts
    return res === needRes && actionRank[act] >= needRank
  })
}

// permAll AND semantics (all must hold, e.g. domain binding write = dns:write+proxy:write)
export const permAll = (granted: string[], need: string | string[]): boolean => {
  const needs = Array.isArray(need) ? need : [need]
  return needs.every((n) => permCovers(granted, n))
}

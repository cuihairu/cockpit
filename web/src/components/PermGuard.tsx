import type { ReactNode } from 'react'
import { usePerm } from '@/hooks/usePerm'

interface PermGuardProps {
  /** Required permission point(s); an array is AND semantics */
  perm: string | string[]
  /** Fallback render when permission is denied (default renders nothing——the "entry not visible" acceptance) */
  fallback?: ReactNode
  children: ReactNode
}

// PermGuard trims UI by permission (the React equivalent of v-perm): wrap write buttons/dangerous actions
// and they render nothing without permission
export const PermGuard = ({ perm, fallback = null, children }: PermGuardProps) => {
  const allowed = usePerm(perm)
  return <>{allowed ? children : fallback}</>
}

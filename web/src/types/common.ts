// Common and API skeleton types
// Resource type definitions
export type ResourceType =
  | 'compute-instance'
  | 'container-service'
  | 'domain'
  | 'certificate'
  | 'service'
  | 'gateway'
  | 'ci-service'
  | 'storage'

// API response
export interface ApiResponse<T> {
  data?: T
  error?: string
  message?: string
}

// Pagination params
export interface PaginationParams {
  current: number
  pageSize: number
}

// Paginated response (matches the backend api.go return format)
export interface PaginatedResponse<T> {
  data: T[]
  total: number
  page: number
  pageSize: number
  totalPages: number
}

export interface StatusResponse {
  services: { running: number; down: number; unknown: number }
  domains: { valid: number; expiring: number }
  certificates: { valid: number; expiring: number }
  infrastructure: { total: number; online: number }
  /** Agent expiry threshold in minutes (0 = server auto-expiry disabled), see D-2026-10-08-3 */
  agentExpireMinutes?: number
}

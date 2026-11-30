export interface EnvVar {
  id: string
  name: string
  kind: 'env' | 'secret'
  accountId: string
  tags: Record<string, string>
  value?: string
  hosts: string[]
  updatedAt: string
  updatedBy: { id: string; name: string }
  canEdit: boolean
  canDelete: boolean
}

const hostLabel = /^[a-z0-9]([a-z0-9-]*[a-z0-9])?$/

export function parseHosts(text: string): string[] {
  return [...new Set(text.split(/[\s,]+/).filter(Boolean).map((h) => h.toLowerCase()))].sort()
}

export function invalidHost(hosts: string[]): string | undefined {
  return hosts.find((h) => {
    const labels = h.split('.')
    return h.length > 253 || labels.length < 2 || !labels.every((l) => l.length <= 63 && hostLabel.test(l)) || /^[0-9]+$/.test(labels.at(-1) ?? '')
  })
}

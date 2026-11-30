import type { ModuleProps } from '../types.ts'
import { DatabaseDetail } from './DatabaseDetail.tsx'
import { DatabasesList } from './DatabasesList.tsx'

export function DatabasesPage({ segments }: ModuleProps) {
  const [name] = segments
  return name ? <DatabaseDetail key={name} name={name} /> : <DatabasesList />
}

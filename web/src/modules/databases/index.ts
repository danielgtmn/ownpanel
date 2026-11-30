import './databases.css'
import { AREA } from '../../shared/areas/index.ts'
import { DatabaseIcon } from '../../shared/ui/index.ts'
import type { PanelModule } from '../types.ts'

export const databasesModule: PanelModule = {
  id: 'databases',
  label: AREA.databases,
  basePath: '/databases',
  railEntry: { icon: DatabaseIcon },
  page: () => import('./DatabasesPage.tsx').then((page) => page.DatabasesPage),
}

import './backups.css'
import { BackupIcon } from '../../shared/ui/index.ts'
import { AREA } from '../../shared/areas/index.ts'
import type { PanelModule } from '../types.ts'

export const backupsModule: PanelModule = {
  id: 'backups',
  label: AREA.backups,
  basePath: '/backups',
  railEntry: { icon: BackupIcon },
  page: () => import('./BackupsPage.tsx').then((page) => page.BackupsPage),
  visible: (user) => user.role === 'admin',
}

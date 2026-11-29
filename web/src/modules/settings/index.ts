import './settings.css'
import { SettingsIcon } from '../../shared/ui/index.ts'
import { AREA } from '../../shared/areas/index.ts'
import type { PanelModule } from '../types.ts'

export const settingsModule: PanelModule = {
  id: 'settings',
  label: AREA.settings,
  basePath: '/settings',
  railEntry: { icon: SettingsIcon },
  page: () => import('./SettingsPage.tsx').then((page) => page.SettingsPage),
}

// Shared selection state for the dashboard settings panels. The panel buttons
// live in the app shell sidebar (layouts/default.vue) while the panels render
// in the page (pages/index.vue), so the selection is lifted into Nuxt useState
// so both sides share one source of truth. The panel list itself lives in
// utils/navigation.ts (DASH_PANELS).
//
// Single-selection (accordion): at most one panel is visible at a time.
// Clicking a panel's button selects it (hiding any other); clicking the
// already-active one deselects it (nothing visible).
import type { DashPanel, DashPanelId } from '~/utils/navigation'

export const useDashPanels = () => {
  const activePanel = useState<DashPanel>('dash-active-panel', () => null)

  const togglePanel = (panel: DashPanelId) => {
    activePanel.value = activePanel.value === panel ? null : panel
  }

  // Select without toggling, for links from other pages and overview cards.
  const selectPanel = (panel: DashPanel) => {
    activePanel.value = panel
  }

  return { activePanel, togglePanel, selectPanel }
}

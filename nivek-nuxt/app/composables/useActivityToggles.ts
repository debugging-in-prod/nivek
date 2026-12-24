// Shared On/Off state for the activity panels. Every panel is mounted at once
// (pages/index.vue), so the switches are fetched once and lifted into useState;
// Command Settings reads and updates the same state (utils/activity.ts).
import { API_ROUTES } from '~/utils/constants'
import { errorMessage } from '~/utils/errorMessage'
import type {
  ActivitiesResponse,
  ActivityKey,
  ActivityStates,
  ActivityUpdateResponse,
} from '~/types/activity'

export const useActivityToggles = () => {
  const states = useState<ActivityStates>('activity-states', () => ({}))
  const loading = useState<boolean>('activity-loading', () => false)
  const loadError = useState<string | null>('activity-load-error', () => null)

  // Call from onMounted. Panels mounting together share the first call.
  async function loadActivities() {
    if (loading.value) return
    loading.value = true
    loadError.value = null
    try {
      const res = await api<ActivitiesResponse>(API_ROUTES.Secure.GetActivities)
      states.value = res.activities
    } catch (err: unknown) {
      console.error('loadActivities failed', err)
      // Don't guess On or Off: the switches show "Unknown" until a retry works.
      states.value = {}
      loadError.value = errorMessage(err, "Couldn't load this switch.")
    } finally {
      loading.value = false
    }
  }

  // Throws on failure and leaves the state as saved.
  async function updateActivity(key: ActivityKey, enabled: boolean) {
    const res = await api<ActivityUpdateResponse>(API_ROUTES.Secure.PutActivity(key), {
      method: 'PUT',
      body: { enabled },
    })
    mergeStates({ [res.key]: res.enabled })
  }

  function mergeStates(changed: ActivityStates) {
    states.value = { ...states.value, ...changed }
  }

  return { states, loading, loadError, loadActivities, updateActivity, mergeStates }
}

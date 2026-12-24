<script setup lang="ts">
import { API_ROUTES } from '~/utils/constants'
import { errorMessage } from '~/utils/errorMessage'
import type { DadResponse } from '~/types/dad'

const dadResponses = ref<DadResponse[]>([])
const newResponse = ref('')
const loading = ref(true)
const error = ref<string | null>(null)

// Track which response is awaiting delete confirmation.
const confirmingDelete = reactive<Record<number, boolean>>({})

const globalResponses = computed(() => dadResponses.value.filter((r) => r.is_global))
const channelResponses = computed(() => dadResponses.value.filter((r) => !r.is_global))

async function getResponses() {
  loading.value = true
  error.value = null
  try {
    dadResponses.value = await api<DadResponse[]>(API_ROUTES.Secure.GetDadResponses)
    dadResponses.value.forEach((r) => (confirmingDelete[r.id] = false))
  } catch (err: unknown) {
    console.error('error fetching dad responses: ', err)
    error.value = errorMessage(err, "Couldn't load your !dad responses.")
  } finally {
    loading.value = false
  }
}

async function addResponse() {
  if (!newResponse.value.trim()) return
  error.value = null
  try {
    await api(API_ROUTES.Secure.PostCreateDadResponse, {
      method: 'POST',
      body: { response: newResponse.value.trim() },
    })
    await getResponses()
    newResponse.value = ''
  } catch (err: unknown) {
    console.error('error creating dad response: ', err)
    error.value = errorMessage(err, "Couldn't add the response.")
  }
}

async function removeResponse(id: number) {
  error.value = null
  try {
    await api(API_ROUTES.Secure.DeleteDadResponse(id), {
      method: 'DELETE',
    })
    await getResponses()
  } catch (err: unknown) {
    console.error('error deleting dad response: ', err)
    error.value = errorMessage(err, "Couldn't remove the response.")
  }
}

onMounted(() => {
  getResponses()
})
</script>

<template>
  <h2 class="panel-title">!dad Responses</h2>
  <ActivityToggle
    activity="dad"
    label="Dad responses"
    on-hint="The bot answers !dad in your chat."
    off-hint="Paused: the bot ignores !dad. Your responses are kept."
  />
  <p class="panel-lede">
    When someone types <code>!dad</code> in your chat, the bot replies with a random line from your
    responses below (plus the shared defaults).
  </p>
  <p class="panel-note">
    Broadcaster/mods can also manage these from chat with <code>!dad add &lt;text&gt;</code> and
    <code>!dad remove &lt;id&gt;</code>.
  </p>

  <form class="panel-form" @submit.prevent="addResponse()">
    <div class="form-group">
      <label for="dadResponse" class="form-label">New response</label>
      <input
        type="text"
        class="form-control"
        id="dadResponse"
        v-model="newResponse"
        placeholder="Enter a !dad response"
        required
      />
    </div>
    <button type="submit" class="btn btn-primary">Add response</button>
  </form>

  <p v-if="error" class="error" role="alert">{{ error }}</p>

  <h3 class="section-label">Your responses</h3>
  <p v-if="loading" class="empty">Loading…</p>
  <ul v-else class="item-list dad-list">
    <li v-if="channelResponses.length === 0" class="empty">
      No custom responses yet — add one above.
    </li>
    <li v-for="resp in channelResponses" :key="resp.id">
      <div class="dad-body">
        <div class="dad-text">{{ resp.response }}</div>
        <div class="meta">#{{ resp.id }} · Used {{ resp.use_count }}×</div>
      </div>
      <div class="item-actions">
        <button
          v-if="!confirmingDelete[resp.id]"
          type="button"
          class="btn btn-sm btn-danger"
          @click="confirmingDelete[resp.id] = true"
        >
          Remove
        </button>
        <template v-else>
          <button type="button" class="btn btn-sm btn-danger" @click="removeResponse(resp.id)">
            Yes, remove
          </button>
          <button
            type="button"
            class="btn btn-sm btn-secondary"
            @click="confirmingDelete[resp.id] = false"
          >
            Cancel
          </button>
        </template>
      </div>
    </li>
  </ul>

  <h3 class="section-label">Defaults (all channels)</h3>
  <ul v-if="!loading" class="item-list dad-list">
    <li v-for="resp in globalResponses" :key="resp.id">
      <div class="dad-body">
        <div class="dad-text">{{ resp.response }}</div>
        <div class="meta">Used {{ resp.use_count }}×</div>
      </div>
      <span class="badge-soft">default</span>
    </li>
  </ul>
</template>

<style scoped>
.dad-list {
  max-height: 400px;
}
.dad-body {
  flex: 1 1 60%;
  min-width: 0;
}
.dad-text {
  overflow-wrap: anywhere;
}
</style>

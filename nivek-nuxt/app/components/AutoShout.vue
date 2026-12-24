<script setup lang="ts">
import { API_ROUTES } from '~/utils/constants'
import { errorMessage } from '~/utils/errorMessage'
import type { AutoShoutChatter } from '~/types/autoshout'

const autoShoutChatters = ref<AutoShoutChatter[]>([])
const chattername = ref('')
const loading = ref(true)
const error = ref<string | null>(null)

// Track which chatter is awaiting delete confirmation.
const confirmingDelete = reactive<Record<number, boolean>>({})

async function getChatters() {
  loading.value = true
  error.value = null
  try {
    autoShoutChatters.value = await api<AutoShoutChatter[]>(API_ROUTES.Secure.GetAutoShoutChatters)
    autoShoutChatters.value.forEach((c) => (confirmingDelete[c.id] = false))
  } catch (err: unknown) {
    console.error('error fetching auto shout chatters: ', err)
    error.value = errorMessage(err, "Couldn't load your AutoShout chatters.")
  } finally {
    loading.value = false
  }
}

async function addNewChatter() {
  error.value = null
  try {
    await api(API_ROUTES.Secure.PostCreateAutoShoutChatter, {
      method: 'POST',
      body: { chattername: chattername.value },
    })
    await getChatters()
    chattername.value = ''
  } catch (err: unknown) {
    console.error('error creating auto shout chatter: ', err)
    error.value = errorMessage(err, "Couldn't add the chatter.")
  }
}

async function removeChatter(id: number) {
  error.value = null
  try {
    await api(API_ROUTES.Secure.DeleteAutoShoutChatter(id), {
      method: 'DELETE',
    })
    await getChatters()
  } catch (err: unknown) {
    console.error('error deleting auto shout chatter: ', err)
    error.value = errorMessage(err, "Couldn't remove the chatter.")
  }
}

onMounted(() => {
  getChatters()
})
</script>

<template>
  <h2 class="panel-title">AutoShout</h2>
  <ActivityToggle
    activity="autoshout"
    label="AutoShout"
    on-hint="The bot shouts out the chatters below."
    off-hint="Paused: nobody is shouted out. Your list is kept."
  />
  <p class="panel-lede"
    >These chatters get an automatic shoutout for their first message in your chat each time you go
    live.</p
  >
  <form class="panel-form" @submit.prevent="addNewChatter()">
    <div class="form-group">
      <label for="chattername" class="form-label">Chatter name</label>
      <input
        type="text"
        class="form-control"
        id="chattername"
        v-model="chattername"
        placeholder="Enter chatter name"
        required
      />
    </div>
    <button type="submit" class="btn btn-primary">Add chatter</button>
  </form>

  <p v-if="error" class="error" role="alert">{{ error }}</p>
  <h3 class="section-label">Your chatters</h3>
  <p v-if="loading" class="empty">Loading…</p>
  <ul v-else class="item-list auto-shout-list">
    <li v-if="autoShoutChatters.length === 0" class="empty">No chatters yet — add one above.</li>
    <li v-for="chatter in autoShoutChatters" :key="chatter.id">
      <div>
        <div class="chatter-name">{{ chatter.chattername }}</div>
        <div class="meta">Shouts: {{ chatter.shout_count }}</div>
      </div>
      <div class="item-actions">
        <button
          v-if="!confirmingDelete[chatter.id]"
          type="button"
          class="btn btn-sm btn-danger"
          @click="confirmingDelete[chatter.id] = true"
        >
          Remove
        </button>
        <template v-else>
          <span class="meta">Remove {{ chatter.chattername }}?</span>
          <button type="button" class="btn btn-sm btn-danger" @click="removeChatter(chatter.id)">
            Yes, remove
          </button>
          <button
            type="button"
            class="btn btn-sm btn-secondary"
            @click="confirmingDelete[chatter.id] = false"
          >
            Cancel
          </button>
        </template>
      </div>
    </li>
  </ul>
</template>

<style scoped>
.auto-shout-list {
  max-height: 600px;
}
.chatter-name {
  font-weight: 600;
  color: var(--color-heading);
}
</style>

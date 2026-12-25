// https://nuxt.com/docs/api/configuration/nuxt-config
export default defineNuxtConfig({
  compatibilityDate: '2025-07-15',
  devtools: { enabled: process.env.NODE_ENV !== 'production' },
  modules: ['@pinia/nuxt', '@nuxt/eslint'],
  css: ['bootstrap/dist/css/bootstrap.min.css', '~/assets/css/main.css'],
  nitro: {
    compressPublicAssets: true,
  },
  hooks: {
    // The DF Dashboard is hidden: app/pages/df/ stays in the repo, but its pages
    // get no route, so /df and everything under it is a normal 404.
    'pages:extend'(pages) {
      const visible = pages.filter((page) => !/^\/df(\/|$)/.test(page.path))
      pages.splice(0, pages.length, ...visible)
    },
  },
  routeRules: {
    '/**': {
      headers: {
        'X-Content-Type-Options': 'nosniff',
        'X-Frame-Options': 'DENY',
        'Referrer-Policy': 'strict-origin-when-cross-origin',
        'Permissions-Policy': 'camera=(), microphone=(), geolocation=()',
        'Content-Security-Policy':
          "default-src 'self'; img-src 'self' data: https:; style-src 'self' 'unsafe-inline'; script-src 'self' 'unsafe-inline'; connect-src 'self' https://ipapi.co; frame-ancestors 'none'; base-uri 'self'; form-action 'self' https://id.twitch.tv",
      },
    },
  },
})

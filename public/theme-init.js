// Loaded before the app so the first paint already has the right theme (CSP forbids inline scripts).
;(function () {
  var v = localStorage.getItem('farranest.theme')
  if (v !== 'dark' && v !== 'light') v = matchMedia('(prefers-color-scheme: dark)').matches ? 'dark' : 'light'
  document.documentElement.dataset.theme = v
  var m = document.querySelector('meta[name="theme-color"]')
  if (m) m.content = v === 'dark' ? '#121512' : '#f1f3f0'
  var l = localStorage.getItem('farranest.lang') || (navigator.language || 'es').slice(0, 2)
  document.documentElement.lang = l === 'en' ? 'en' : 'es'
})()

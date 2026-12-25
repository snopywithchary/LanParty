// The desktop WebView belongs to the packaged client. A message, link or
// dropped file must never replace it with a document controlled by its sender.
(() => {
  const blockLink = (event) => {
    if (event.target.closest?.('a[href], area[href]')) event.preventDefault()
  }
  document.addEventListener('click', blockLink, true)
  document.addEventListener('auxclick', blockLink, true)
  document.addEventListener('drop', (event) => event.preventDefault(), true)
  window.navigation?.addEventListener('navigate', (event) => {
    if (!event.hashChange && event.navigationType !== 'reload') event.preventDefault()
  })
})()

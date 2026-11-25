const { app, BrowserWindow, session } = require('electron')

app.setPath('userData', process.env.RELAY_BROWSER_PROFILE)
app.whenReady().then(() => {
  const window = new BrowserWindow({
    webPreferences: { sandbox: true, contextIsolation: true, nodeIntegration: false },
  })
  window.loadURL('about:blank')
  process.on('message', async (origin) => {
    try {
      await session.defaultSession.fetch(`${origin}/main-fetch`)
      process.send({
        ok: true,
        electron: process.versions.electron,
        chromium: process.versions.chrome,
      })
    } catch (error) {
      process.send({ ok: false, error: String(error) })
    }
  })
})
app.on('window-all-closed', () => app.quit())

import { type ReactNode, useCallback, useEffect, useMemo, useState } from 'react'

import { createClient, type HubClient } from './api/client.ts'
import {
  desktopProfiles,
  inDesktopShell,
  shellStream,
  styleDesktopTitleBar,
  transport,
} from './api/desktop.ts'
import { forgetHubUrl, hubUrl, normalise, setHubUrl } from './api/hub-url.ts'
import type { Hub } from './api/types.ts'
import { HubAddressScreen } from './screens/hub-address-screen.tsx'
import { HubScreen } from './screens/hub-screen.tsx'
import { LoginScreen } from './screens/login-screen.tsx'
import { DesktopTitleBar } from './ui/desktop-title-bar.tsx'
import { AddHubScreen, HubTabs, useProfiles } from './ui/hub-profiles.tsx'
import { useTheme } from './ui/theme.ts'

/**
 * The whole app, as three questions asked in order: where is the hub, who are
 * you, and then everything else.
 *
 * The first two are answered once; the third owns the app's screens. Archived
 * passages use fragment addresses so copied links and browser history work
 * without a server-side router, including inside the desktop shell.
 *
 * In a browser the hub's address is what the operator typed, kept in this
 * browser. In the desktop shell it is the active profile's: every profile is
 * its own origin bound to one hub, and adding a hub is logging in to it.
 */

export function App() {
  const currentTheme = useTheme()

  useEffect(() => {
    void styleDesktopTitleBar(currentTheme)
  }, [currentTheme])

  return inDesktopShell() ? <ShellApp /> : <BrowserApp />
}

function BrowserApp() {
  const [address, setAddress] = useState(hubUrl)
  const api = useMemo(
    () => (address === '' ? undefined : createClient(address, { send: transport() })),
    [address],
  )

  const elsewhere = useCallback(() => {
    forgetHubUrl()
    setAddress('')
  }, [])

  if (!api) {
    return <HubAddressScreen initial="" onAddress={(url) => setAddress(setHubUrl(url))} />
  }

  return <Session key={api.origin} api={api} onElsewhere={elsewhere} />
}

function ShellApp() {
  const state = useProfiles()
  // R13: an install from before profiles kept its hub address in the storage
  // of `app://distributed`. With an empty store this page is always that
  // origin, the main process's bootstrap, so an empty store and a stored
  // address are the whole condition. `adopting` holds the screen blank while
  // the main process turns the address into the first profile; `prefill` is
  // an address it refused, offered on the Add hub screen instead, with the
  // refusal as the form's error.
  const [adopting, setAdopting] = useState(false)
  const [prefill, setPrefill] = useState('')
  const [adoptionFailure, setAdoptionFailure] = useState<string>()
  const [askedToAdopt, setAskedToAdopt] = useState(false)

  useEffect(() => {
    if (state === undefined || askedToAdopt) return
    setAskedToAdopt(true)
    const stored = hubUrl()
    const profiles = desktopProfiles()
    if (state.profiles.length > 0 || stored === '' || !profiles) return

    let url: string
    try {
      url = normalise(stored)
    } catch {
      setPrefill(stored)
      return
    }
    setAdopting(true)
    profiles.adopt({ url, alias: new URL(url).hostname, color: 'blue' }).catch((error: unknown) => {
      setPrefill(stored)
      setAdoptionFailure(
        `Could not add the stored hub address: ${error instanceof Error ? error.message : String(error)}`,
      )
      setAdopting(false)
    })
  }, [state, askedToAdopt])

  // The page's own profile is the one at its origin. `state.active` only marks
  // a tab: the main process writes it once the window has loaded the other
  // origin, so a page that has just loaded may still read the previous one,
  // and a client built from it would send this profile's requests elsewhere.
  const own = state?.profiles.find((profile) => profile.host === location.host)
  const address = own?.url
  // The transport is decided once, here, rather than inside the client: in the
  // desktop shell the requests are made by Electron's main process so that the
  // session cookie has a jar of its own, kept under the page's profile. Nothing
  // below this line knows which one it got.
  const api = useMemo(
    () =>
      address === undefined
        ? undefined
        : createClient(address, { send: transport(), stream: shellStream() }),
    [address],
  )

  // Nothing but the window chrome until the store has answered, so the Add hub
  // screen never flashes at somebody whose profile is on its way.
  if (state === undefined || (adopting && state.profiles.length === 0)) return <DesktopTitleBar />

  const tabs = state.profiles.length > 0 ? <HubTabs state={state} /> : null

  if (!api) {
    return (
      <>
        <DesktopTitleBar>{tabs}</DesktopTitleBar>
        <AddHubScreen key={prefill} initialAddress={prefill} initialFailure={adoptionFailure} />
      </>
    )
  }

  return <Session key={api.origin} api={api} tabs={tabs} />
}

/** Who you are, then everything else, against one hub. */
function Session({
  api,
  tabs,
  onElsewhere,
}: {
  api: HubClient
  tabs?: ReactNode
  onElsewhere?: () => void
}) {
  // Undefined until the hub has been asked. The session is a cookie this code
  // cannot read, so whether we are logged in is the hub's answer rather than
  // something to infer from what is in storage.
  const [loggedIn, setLoggedIn] = useState<boolean>()
  const [hub, setHub] = useState<Hub>()

  useEffect(() => {
    let current = true
    api
      .authState()
      .then((state) => {
        if (current) setLoggedIn(state.authenticated)
      })
      .catch(() => {
        // A hub that cannot be asked is a hub that cannot log anybody in
        // either, and the login screen is where that is said.
        if (current) setLoggedIn(false)
      })

    return () => {
      current = false
    }
  }, [api])

  // What the hub says it is, asked once a login is in hand. It answers the
  // enrollment line on the nodes screen, and it is the first proof that the
  // address the operator gave is a hub at all.
  useEffect(() => {
    if (!loggedIn) return

    let current = true
    api
      .hub()
      .then((described) => {
        if (current) setHub(described)
      })
      .catch(() => {
        // The screens each say what went wrong with their own request; a hub
        // that cannot describe itself costs the enrollment line and nothing
        // more, and a second error banner about it would be noise.
      })

    return () => {
      current = false
    }
  }, [api, loggedIn])

  const logIn = useCallback(() => setLoggedIn(true), [])
  const logOut = useCallback(() => setLoggedIn(false), [])

  // Asking takes a round trip. Showing the login screen during it would flash
  // a password box at somebody who is already logged in.
  if (loggedIn === undefined) return <DesktopTitleBar>{tabs}</DesktopTitleBar>

  if (!loggedIn) {
    return (
      <>
        <DesktopTitleBar>{tabs}</DesktopTitleBar>
        <LoginScreen api={api} onLogIn={logIn} onElsewhere={onElsewhere} />
      </>
    )
  }

  return <HubScreen api={api} hub={hub} onLogOut={logOut} tabs={tabs} />
}

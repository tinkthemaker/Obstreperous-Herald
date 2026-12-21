import { useCallback, useEffect, useState, type Dispatch, type SetStateAction } from 'react'
import { apiClient, ApiError } from '../api/client'
import type { AuthStatus, PasskeyRecord } from '../api/types'
import type { OfflineStore } from '../lib/offlineStore'
import {
  isPasskeySupported,
  startPasskeyLogin,
  startPasskeyRegistration,
} from '../lib/webauthn'
import { describeError, isBrowserOffline } from './helpers'

const LOCAL_SIGNOUT_WARNING =
  'Signed out on this device. Could not reach server to end the remote session.'

export interface UseAuthActionsParams {
  setAuth: Dispatch<SetStateAction<AuthStatus | null>>
  offlineStore: OfflineStore
  setIsOffline: Dispatch<SetStateAction<boolean>>
  setError: Dispatch<SetStateAction<string | null>>
  clearLocalSession: () => Promise<void>
}

export interface AuthActionsResult {
  authLoading: boolean
  authVerified: boolean
  offerPasskeyEnrollment: boolean
  refreshAuth: () => Promise<void>
  setup: (username: string, password: string) => Promise<void>
  login: (password: string, username?: string) => Promise<boolean>
  loginWithPasskey: (username?: string) => Promise<void>
  registerPasskey: (name: string) => Promise<PasskeyRecord>
  dismissPasskeyPrompt: () => void
  logout: () => Promise<void>
  logoutAll: () => Promise<void>
}

export function useAuthActions({
  setAuth,
  offlineStore,
  setIsOffline,
  setError,
  clearLocalSession,
}: UseAuthActionsParams): AuthActionsResult {
  const [authLoading, setAuthLoading] = useState(true)
  const [authVerified, setAuthVerified] = useState(false)
  const [offerPasskeyEnrollment, setOfferPasskeyEnrollment] = useState(false)

  const refreshAuth = useCallback(async () => {
    const cachedAuth = await offlineStore.loadAuth()
    const hydratedFromCache = Boolean(
      cachedAuth &&
        !cachedAuth.setup_required &&
        (!cachedAuth.auth_enabled || cachedAuth.authenticated),
    )
    if (hydratedFromCache && cachedAuth) {
      setAuth(cachedAuth)
      setAuthLoading(false)
    } else {
      setAuthLoading(true)
    }

    if (isBrowserOffline() && cachedAuth) {
      setAuth(cachedAuth)
      setIsOffline(true)
      setAuthLoading(false)
      setAuthVerified(true)
      return
    }

    try {
      const status = await apiClient.getAuthStatus()
      setAuth(status)
      setIsOffline(false)
      void offlineStore.saveAuth(status)
    } catch (err) {
      if (cachedAuth && !(err instanceof ApiError)) {
        setAuth(cachedAuth)
        setIsOffline(true)
      } else {
        setError(describeError(err, 'check sign-in status'))
      }
    } finally {
      setAuthLoading(false)
      setAuthVerified(true)
    }
  }, [offlineStore, setAuth, setError, setIsOffline])

  useEffect(() => {
    void refreshAuth()
  }, [refreshAuth])

  const applyAuth = useCallback(
    (status: AuthStatus, offerPasskey: boolean) => {
      setAuth(status)
      setError(null)
      setAuthVerified(true)
      void offlineStore.saveAuth(status)
      setOfferPasskeyEnrollment(offerPasskey)
    },
    [offlineStore, setAuth, setError],
  )

  const setup = useCallback(async (username: string, password: string) => {
    const status = await apiClient.setupOwner(username, password)
    applyAuth(
      status,
      isPasskeySupported() && Boolean(status.passkeys_enabled),
    )
  }, [applyAuth])

  const login = useCallback(
    async (password: string, username?: string): Promise<boolean> => {
      setError(null)
      try {
        const status = await apiClient.login(password, username)
        applyAuth(
          status,
          Boolean(status.authenticated) &&
            status.auth_method !== 'passkey' &&
            isPasskeySupported() &&
            Boolean(status.passkeys_enabled),
        )
        return true
      } catch (err) {
        if (err instanceof ApiError && err.status === 401) {
          return false
        }
        setError(
          err instanceof Error && err.message.length > 0
            ? err.message
            : 'Could not sign in.',
        )
        return false
      }
    },
    [applyAuth, setError],
  )

  const loginWithPasskey = useCallback(async (username?: string) => {
    const challenge = await apiClient.beginPasskeyLogin(username)
    const credential = await startPasskeyLogin(challenge.options)
    const status = await apiClient.finishPasskeyLogin(
      challenge.challenge_id,
      credential,
    )
    applyAuth(status, false)
  }, [applyAuth])

  const registerPasskey = useCallback(
    async (name: string): Promise<PasskeyRecord> => {
      const challenge = await apiClient.beginPasskeyRegistration()
      const credential = await startPasskeyRegistration(challenge.options)
      const result = await apiClient.finishPasskeyRegistration(
        challenge.challenge_id,
        name,
        credential,
      )
      applyAuth(result.auth, false)
      return result.passkey
    },
    [applyAuth],
  )

  const dismissPasskeyPrompt = useCallback(() => {
    setOfferPasskeyEnrollment(false)
  }, [])

  const finishLocalSignOut = useCallback(async (failure: unknown) => {
    try {
      await clearLocalSession()
    } finally {
      setAuth((prev) => {
        const next = prev ? { ...prev, authenticated: false, auth_method: undefined } : { auth_enabled: true, authenticated: false }
        void offlineStore.saveAuth(next).catch(() => {})
        return next
      })
      setOfferPasskeyEnrollment(false)
      setError(failure ? LOCAL_SIGNOUT_WARNING : null)
    }
  }, [clearLocalSession, offlineStore, setAuth, setError])

  const logout = useCallback(async () => {
    let failure: unknown = null
    try {
      await apiClient.logout()
    } catch (err) {
      failure = err
    } finally {
      await finishLocalSignOut(failure)
    }
  }, [finishLocalSignOut])

  const logoutAll = useCallback(async () => {
    let failure: unknown = null
    try {
      await apiClient.logoutAll()
    } catch (err) {
      failure = err
    } finally {
      await finishLocalSignOut(failure)
    }
  }, [finishLocalSignOut])

  return {
    authLoading,
    authVerified,
    offerPasskeyEnrollment,
    refreshAuth,
    setup,
    login,
    loginWithPasskey,
    registerPasskey,
    dismissPasskeyPrompt,
    logout,
    logoutAll,
  }
}

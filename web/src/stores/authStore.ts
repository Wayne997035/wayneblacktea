import { create } from 'zustand'

// [F1224-281] 'unreachable' = the server did not tell us whether we are signed in.
type Status = 'loading' | 'authenticated' | 'unauthenticated' | 'unreachable'

type AuthStore = {
  status: Status
  setStatus: (s: Status) => void
}

export const useAuthStore = create<AuthStore>((set) => ({
  status: 'loading',
  setStatus: (status) => set({ status }),
}))

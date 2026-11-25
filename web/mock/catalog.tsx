import type { ReactNode } from 'react'

export type Scene = { id: string; name: string; render: () => ReactNode }
export type Mock = { id: string; title: string; scenes: Scene[] }

const modules = import.meta.glob<Mock>('./*.mock.tsx', { eager: true })
export const mocks = Object.values(modules)

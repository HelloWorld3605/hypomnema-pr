import { BriefcaseBusiness, Clapperboard, Globe, Network, Newspaper, Users } from "lucide-react"
import type { ComponentType } from "react"

import {
  AppStoreIcon,
  ArxivIcon,
  BilibiliIcon,
  BlueskyIcon,
  DevToIcon,
  GitHubIcon,
  GooglePlayIcon,
  InstagramIcon,
  RedditIcon,
  ThreadsIcon,
  TikTokIcon,
  WeiboIcon,
  XiaohongshuIcon,
  XIcon,
  YCombinatorIcon,
  YouTubeIcon,
  ZhihuIcon,
} from "@/components/icons/brand-icons"

// The mark each listening source's card leads with (issue #1373), one entry a source, as postiz keys a channel's
// icon on its platform's id (launches.component.tsx:791, /icons/platforms/<identifier>.png) and the Web search page
// its providers' (provider-marks.tsx). A brand's mark is Simple Icons' (brand-icons.tsx). The web and careers pages
// are no brands, so they take a lucide icon; so do the brands Simple Icons 16.39.0 has no mark of (LinkedIn,
// Techmeme, Toutiao and Douyin), and Facebook, whose guidelines ask for a white f on its blue circle and forbid its
// name beside the logo, as a card's title is (https://www.meta.com/brand/resources/facebook/logo/; review round 1 of
// PR #1388). Hacker News shows Y Combinator's mark, which it wears itself.

export type SourceMark = {
  icon: ComponentType<{ className?: string }>
  // brand: the mark is the brand's own, in its colours; else a neutral icon in the muted text colour.
  brand: boolean
}

const brand = (icon: SourceMark["icon"]): SourceMark => ({ icon, brand: true })
const neutral = (icon: SourceMark["icon"]): SourceMark => ({ icon, brand: false })

const marks: Record<string, SourceMark> = {
  web: neutral(Globe),
  reddit: brand(RedditIcon),
  youtube: brand(YouTubeIcon),
  google_play: brand(GooglePlayIcon),
  app_store: brand(AppStoreIcon),
  hackernews: brand(YCombinatorIcon),
  github: brand(GitHubIcon),
  arxiv: brand(ArxivIcon),
  techmeme: neutral(Newspaper),
  devto: brand(DevToIcon),
  bluesky: brand(BlueskyIcon),
  toutiao: neutral(Newspaper),
  bilibili: brand(BilibiliIcon),
  careers: neutral(BriefcaseBusiness),
  facebook: neutral(Users),
  instagram: brand(InstagramIcon),
  threads: brand(ThreadsIcon),
  x: brand(XIcon),
  linkedin: neutral(Network),
  tiktok: brand(TikTokIcon),
  zhihu: brand(ZhihuIcon),
  weibo: brand(WeiboIcon),
  douyin: neutral(Clapperboard),
  xiaohongshu: brand(XiaohongshuIcon),
}

// sourceMark is a source's mark; undefined for a source the client does not know, whose card shows its initial.
export function sourceMark(source: string): SourceMark | undefined {
  return Object.hasOwn(marks, source) ? marks[source] : undefined
}

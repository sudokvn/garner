# How garner chooses releases

garner judges every release a search finds by the show's [profile](profiles.md) and by the rules on this page. The profile sets the preferences: the audio languages and resolutions the show accepts, best first. The rules apply under every profile. Apart from the preferences, `dual_audio` and `unnamed_audio`, no setting changes them.

## Verdicts

Every release gets one of three verdicts, with the reasons for it. The terminal interface shows them in every search.

| Verdict | What garner does |
| --- | --- |
| Accepted | The monitor downloads the best accepted release on its own. |
| Last resort | garner downloads it only when you choose it, or when you ask for the best release of an episode and no accepted release is left to try. A last resort can also replace a failed last resort that garner chose. |
| Rejected | garner downloads it only when you choose it. |

Indexers often list a release more than once under the same name, as separate uploads that can differ in whether they still download completely. garner tells uploads apart by the indexer's ID. On its own, it never picks an upload that failed or was cancelled for the episode, even after a new search. It can still pick another upload of the same release, and you can choose any upload by hand.

In the terminal interface's releases list, the Tried column shows what came of each upload garner tried. The WHY panel shows when the selected upload was posted and links to its page at the indexer, where other users may have commented on it.

## Always rejected

garner rejects a release when:

- it cannot tell which episode the release holds
- the release does not hold the episode searched for
- the name marks extra content instead of a regular episode, such as a season labelled `Extras`, `Bonus` or `Extended Clip`
- the group name marks a raw release without subtitles, such as `Quay-Raws`
- an upscale label follows the resolution, as in `1080p.AI.Enhanced`
- the indexer files the release under another show, unless the name gives the year the show first aired. Indexers sometimes confuse a show with its remake or original of the same name, and the year tells them apart.
- the release is a full Blu-ray disc, such as an ISO image or a BDMV folder. garner cannot import discs.
- the release is a remux, an unchanged copy of a disc
- its source is a DVD or a TV recording in standard definition
- the name states one resolution, and it is below 720p or 2160p or higher
- its audio is in none of the profile's languages
- no preference of the profile has its resolution in its audio language
- the profile has only `original`, and TheTVDB names no original language for the show
- in an episode search, the library has the episode in the same or a better preference already. A better source alone, such as Blu-ray instead of web, does not replace a file. A season search judges packs without this rule. When garner imports a pack, the pack's other episodes keep their file if it meets the same or a better preference.

A Blu-ray release that names a disc codec (`AVC`, `HEVC`, `VC-1` or `MPEG-2`) but no encoder (`x264` or `x265`) also counts as a full disc. This rule does not apply to rips or to German `DL` or `ML` releases, which often name only the codec. An explicit disc label such as `BD50` still counts.

## Only a last resort

A release is only a last resort when:

- the name states no resolution, or two different ones
- all of these hold:
  - the profile has `unnamed_audio = "fallback"`
  - neither the indexer nor the name names an audio language
  - the name marks the audio as dual, multi or dubbed
  - the show's original language is unknown or not among the profile's languages

  With `unnamed_audio = "reject"`, such a release is rejected.

## The audio of a release

`OmU`, `OmdU` and `OmeU` mean original audio with subtitles. For these releases, garner uses the show's original language even if the indexer reports the subtitle language as audio. If TheTVDB does not name the original language, garner rejects the release.

Otherwise, garner takes a release's audio languages from the first of these that names any:

1. the languages the indexer reports
2. the languages the release's name states
3. the show's original language, because release names usually leave it out

When garner finds no language this way, it rejects the release unless it is a last resort as described above. A release whose audio language garner assumed ranks behind one whose language is named. The file check before import confirms the language.

## Order

garner ranks the releases of a search by these rules. Each rule decides only between releases that the rules before it rank equal:

1. Accepted releases before last resorts, and last resorts before rejected releases.
2. The better preference of the profile. A last resort without a known resolution counts as the best preference its audio language allows.
3. A release far larger than its resolution needs goes after the others: above 150 MB per minute of runtime at 1080p, or above 75 MB per minute at 720p. garner compares only when the size, the runtime and one resolution are known.
4. When several aired episodes of the season are missing, a pack that holds all of them.
5. A release that holds exactly the searched episode, without doubt, before packs and uncertain matches.
6. A release whose audio language is named before one whose language garner assumed.
7. Under a profile with `dual_audio = "prefer"`, a release that also has the show's original audio, when the preference's language is another one.
8. The source: WEB-DL first, then WEBRip and releases that only say WEB, then Blu-ray, then HDTV and HDRip. A release that names no source comes last.
9. More fixes first: each PROPER or REPACK counts one, and a version such as v2 counts its number.
10. The newest release.

## The file check before import

garner imports the video files of a download. It leaves out samples and files less than a tenth of the size of the largest one. When a download holds several videos, it also leaves out those it cannot assign to an episode, and those of other episodes whose file in the library meets the same or a better preference. FFprobe then reads each remaining video, and garner rejects the download when:

- the download holds no video file, or no video of the episode the release was downloaded for
- FFprobe cannot read a video
- a video has no video track or no audio track
- the video is below 720p, or 2160p or higher. garner reads the resolution as releases name it, from the width or the height, so a widescreen 1920×800 video counts as 1080p.
- the preference the release meets is 1080p, but the video is smaller
- no audio track is in the language of the preference the release meets, or for a last resort, in one of the profile's languages. When no audio track carries a language tag garner knows, the video passes. For a release you chose by hand, a missing language is only noted.
- a video runs longer than one and a half times the episodes' runtime plus five minutes, or shorter than half of it. garner checks the length only when TheTVDB lists a runtime and FFprobe reports the video's duration.

A late subtitle can make a file look longer than the video. If a file with subtitles looks too long and its only video track reports a shorter duration, garner checks the track's timestamps. When they confirm the shorter duration, garner applies the same limits to the video and notes both lengths in the file check.

When garner cannot read SABnzbd's folder or FFprobe does not run, the import stops instead, until you fix the problem and retry it.

## After a failed download

garner downloads another release when a download fails in a way another release may avoid: the file check rejected it, or SABnzbd reports a problem of the release itself, such as missing articles, a failed repair, a missing part of the archive, a password or encryption. A failure of the disk, of permissions or one garner does not recognise starts no other release.

- When the file check rejected the download, garner deletes it from SABnzbd's folder, as [What garner changes](library.md#what-garner-changes) describes.
- It takes the best release left in the latest results of the same search, the episode's or the season's, and skips uploads that failed or were cancelled before. Another upload of the failed release is not skipped.
- It keeps what was asked for. A release you chose is replaced only by another upload of it, and the new download is still your choice. A release garner chose is replaced only by one with the same verdict and preference: German 1080p by German 1080p, a last resort by a last resort.
- After the fourth failed download of the episode since that search, including downloads you chose by hand, garner stops.
- When garner stops, the episode's page says why, and the choice is yours. For a monitored show, a later search still downloads the best release the profile accepts, which may meet a lower preference.

## TV and anime

Every show has a type, TV or anime. A show in TheTVDB's genre Anime gets the type anime when you add it, and every new show gets the profile its type has as the default. To change a show's type or profile, press `p` on its details page. The type decides three things:

- **Numbering.** When a number such as 101 could mean season 1, episode 1 or episode 101, anime reads it as episode 101 first, and TV as season 1, episode 1.
- **Absolute numbering.** Some groups number an anime's episodes through the whole show instead of by TheTVDB's seasons. Episode 59 is then E059 or S01E059, even when TheTVDB places it in season 2. garner counts the show's regular episodes in aired order to find it, and reads a season 1 episode past the end of TheTVDB's season 1 the same way. Indexers file these releases under no season and episode garner could search by, so for anime garner also searches the show's English and German titles with the absolute number, such as `Harbor Precinct 059`. It does so for episodes outside season 1 and for every episode of a show with 100 episodes or more. The number has two digits. From 100 episodes, garner searches it with both two and three digits, and from 1000 episodes with three and four, because episodes released before the show grew keep the shorter number. The terminal interface shows the absolute number next to the season and episode where they differ, such as `S02E01 · 59`.
- **Library folder.** New files of anime shows go to `library.anime`, those of TV shows to `library.tv`. Changing the type does not move files already in the library.

TheXEM's scene numbering applies to every show.

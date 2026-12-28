package ui

// Nerd Font glyphs (Nerd Fonts v3, Material Design Icons) used when the
// nerd-font-glyphs setting is enabled. They render as tofu boxes on terminals
// without a Nerd Font, which is why every use site falls back to plain
// unicode markers by default.
const (
	NerdRadioOn  = "\U000f043e"
	NerdRadioOff = "\U000f043d"

	NerdCheckOn  = "\U000f0132"
	NerdCheckOff = "\U000f0131"
	NerdCheckMid = "\U000f0856"

	NerdMark     = "\U000f012c"
	NerdCross    = "\U000f0156"
	NerdAlert    = "\U000f0026"
	NerdChevron  = "\U000f0142"
	NerdBookmark = "\U000f00c0"

	// Loaded context, media, and runtime activity icons (nf-md-*).
	NerdDocument = "\U000f09ee" // nf-md-file_document_outline (AGENTS.md instructions)
	NerdSkill    = "\U000f140b" // nf-md-lightning_bolt (loaded skill)
	NerdFile     = "\U000f0224" // nf-md-file_outline (read files)
	NerdImage    = "\U000f0976" // nf-md-image_outline (image attachment/tool)
	NerdAudio    = "\U000f057e" // nf-md-volume_high (audio attachment)
	NerdVideo    = "\U000f0bdc" // nf-md-video_outline (video attachment)
	NerdAttach   = "\U000f03e2" // nf-md-paperclip (media attachment/tool)
	NerdThinking = "\U000f0336" // nf-md-lightbulb_outline (folded reasoning)
	NerdPlay     = "\U000f040e" // nf-md-play (in-progress plan step)
	NerdCircle   = "\U000f0766" // nf-md-circle_outline (pending plan step)
	NerdProgress = "\U000f0aa1" // nf-md-circle_slice_4 (busy indicator)
	NerdSparkle  = "\U000f0674" // nf-md-creation (chat/assistant emblem)
)

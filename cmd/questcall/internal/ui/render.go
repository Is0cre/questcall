package ui

import (
	"fmt"
	"image"
	"image/color"
	"math"
	"strings"
	"time"
)

const (
	ScreenWidth      = 1280
	ScreenHeight     = 720
	AvatarSize       = 68
	ActiveAvatarSize = 78
	WaveformBars     = 44
	stripTop         = 540
	fadeHeight       = 22
)

// ContactView represents one contact card's display state.
type ContactView struct {
	Name       string
	ChatID     int64
	PublicKey  string
	IsHandheld bool
	IsGroup    bool
	GroupCount int
	Presence   string // "", "LAN", "MESH", "OFFLINE"
	Avatar     *image.RGBA
	Unread     int
	HasMessage bool
	ClipIndex  int
	ClipTotal  int
	ClipSender string
}

// ClipView represents one cached incoming voice clip shown in the D-pad clip menu.
type ClipView struct {
	MessageID   int64
	Index       int
	Total       int
	Sender      string
	DurationSec int
	ReceivedAt  time.Time
	Unread      bool
	Playing     bool
}

// ViewState holds all immutable state needed to render one frame (1280x720, 640x480, etc.).
type ViewState struct {
	Width            int
	Height           int
	Background       *image.RGBA
	Contacts         []ContactView
	Selected         int
	Recording        bool
	Playing          bool
	RecLevel         float32
	RecWaveform      []float32
	RecPeaks         []float32
	RecElapsed       time.Duration
	PlayProgress     float32
	WiFiOnline       bool
	Syncing          bool
	QueuedCount      int
	Toast            string
	MockMode         bool
	Tick             int
	SetupMode        bool
	SetupURL         string
	SetupPIN         string
	SetupIPv6        string
	SetupHasContacts bool
	SetupQR          *QRCode
	NetplayActive    bool
	NetplayPeer      string
	NetplayAddr      string
	ClipMenuOpen     bool
	ClipMenuTitle    string
	ClipMenuItems    []ClipView
	ClipMenuSelected int
}

type layoutMetrics struct {
	w, h         int
	compact      bool
	stripTop     int
	fadeH        int
	avatarSize   int
	cardW, cardH int
	cardGap      int
	maxVisible   int
	barCount     int
	barX, barW   int
	barGap       int
	barBaseY     int
	barMaxH      int
	recAvatarX   int
	recTextX     int
	timerX       int
	titleScale   int
	bodyScale    int
	hintScale    int
}

func computeLayout(w, h int) layoutMetrics {
	if w <= 0 || h <= 0 {
		w, h = ScreenWidth, ScreenHeight
	}
	if w < 960 || h < 600 {
		// Compact handheld resolution (e.g. 640x480 RG35XX / R36S / RGB30)
		stripH := 148
		return layoutMetrics{
			w: w, h: h, compact: true,
			stripTop:   h - stripH,
			fadeH:      16,
			avatarSize: 48,
			cardW:      164,
			cardH:      104,
			cardGap:    16,
			maxVisible: 3,
			barCount:   30,
			barX:       282,
			barW:       6,
			barGap:     4,
			barBaseY:   h - 28,
			barMaxH:    82,
			recAvatarX: 44,
			recTextX:   82,
			timerX:     186,
			titleScale: 2,
			bodyScale:  2,
			hintScale:  1,
		}
	}
	return layoutMetrics{
		w: w, h: h, compact: false,
		stripTop:   h - 180,
		fadeH:      fadeHeight,
		avatarSize: AvatarSize,
		cardW:      184,
		cardH:      124,
		cardGap:    20,
		maxVisible: 5,
		barCount:   WaveformBars,
		barX:       470,
		barW:       10,
		barGap:     6,
		barBaseY:   h - 36,
		barMaxH:    104,
		recAvatarX: 76,
		recTextX:   140,
		timerX:     340,
		titleScale: 3,
		bodyScale:  2,
		hintScale:  2,
	}
}

var (
	colTextPrimary = color.RGBA{0xF8, 0xFA, 0xFC, 0xFF}
	colTextMuted   = color.RGBA{0xCB, 0xD5, 0xE1, 0xFF}
	colTeal        = color.RGBA{0x2D, 0xD4, 0xBF, 0xFF}
	colGreen       = color.RGBA{0x22, 0xC5, 0x5E, 0xFF}
	colAmber       = color.RGBA{0xF5, 0x9E, 0x0B, 0xFF}
	colRed         = color.RGBA{0xEF, 0x44, 0x44, 0xFF}
	colCoral       = color.RGBA{0xFB, 0x71, 0x85, 0xFF}
)

// RenderFrame composites the minimalist bottom-strip UI, status pill, and optional
// Setup QR / Netplay overlay onto a w x h canvas (default 1280x720).
func RenderFrame(st ViewState) *image.RGBA {
	w, h := st.Width, st.Height
	if w <= 0 || h <= 0 {
		w, h = ScreenWidth, ScreenHeight
	}
	m := computeLayout(w, h)

	img := image.NewRGBA(image.Rect(0, 0, w, h))
	if st.Background != nil && len(st.Background.Pix) == len(img.Pix) {
		copy(img.Pix, st.Background.Pix)
	} else {
		bg := DefaultStarryBackgroundForSize(w, h)
		copy(img.Pix, bg.Pix)
	}

	statusLeftX := drawTopRightStatusPill(img, m, st)
	if !st.SetupMode {
		drawTopRightUnreadPill(img, m, st, statusLeftX)
	}

	if st.SetupMode {
		drawSetupOverlay(img, m, st)
		return img
	}

	if st.NetplayActive {
		drawNetplayBanner(img, m, st)
	}

	clipMenuVisible := !st.Recording && st.ClipMenuOpen && len(st.ClipMenuItems) > 0
	if clipMenuVisible {
		drawClipMenuOverlay(img, m, st)
	}

	if st.Toast != "" {
		toastScale := m.bodyScale
		if m.compact {
			toastScale = 1
		}
		tw, _ := MeasureText(toastScale, st.Toast)
		pw := tw + 30
		ty := m.stripTop - 50
		if st.NetplayActive {
			ty -= 46
		}
		if clipMenuVisible {
			ty = 14
		}
		drawTranslucentRoundedRect(img, (w-pw)/2, ty, pw, 30, 14, color.RGBA{0x0A, 0x0F, 0x1E, 0xD4}, color.RGBA{0x2D, 0xD4, 0xBF, 0x90})
		DrawTextCentered(img, w/2, ty+8, toastScale, colTextPrimary, st.Toast)
	}

	drawBottomStrip(img, m, st)
	return img
}

func drawTopRightStatusPill(img *image.RGBA, m layoutMetrics, st ViewState) int {
	dotCol := colRed
	if st.WiFiOnline {
		if st.Syncing {
			dotCol = colAmber
		} else {
			dotCol = colGreen
		}
	}

	label := ""
	if st.QueuedCount > 0 {
		label = fmt.Sprintf("%d", st.QueuedCount)
	}
	if st.MockMode {
		if label != "" {
			label = "MOCK " + label
		} else {
			label = "MOCK"
		}
	}

	pillH := 30
	pillW := 32
	scale := 2
	if m.compact {
		pillH = 24
		pillW = 26
		scale = 1
	}
	if label != "" {
		lw, _ := MeasureText(scale, label)
		pillW = pillH + lw + 12
	}
	px := m.w - 16 - pillW
	py := 14

	drawTranslucentRoundedRect(img, px, py, pillW, pillH, pillH/2, color.RGBA{0x0A, 0x0F, 0x1E, 0xC8}, color.RGBA{0xFF, 0xFF, 0xFF, 0x38})
	drawFilledCircle(img, px+pillH/2, py+pillH/2, pillH/5, dotCol)
	if label != "" {
		txtCol := colTextPrimary
		if st.QueuedCount > 0 {
			txtCol = colAmber
		}
		DrawText(img, px+pillH-2, py+(pillH-8*scale)/2, scale, txtCol, label)
	}
	return px
}

func drawTopRightUnreadPill(img *image.RGBA, m layoutMetrics, st ViewState, statusLeftX int) {
	totalUnread := 0
	for _, c := range st.Contacts {
		if c.Unread > 0 {
			totalUnread += c.Unread
		}
	}
	if totalUnread <= 0 {
		return
	}

	label := fmt.Sprintf("NEW %d", totalUnread)
	if totalUnread > 99 {
		label = "NEW 99+"
	}

	pillH := 30
	scale := 2
	gap := 10
	dotR := 5
	if m.compact {
		pillH = 24
		scale = 1
		gap = 8
		dotR = 4
	}
	lw, _ := MeasureText(scale, label)
	pillW := pillH + lw + 10
	px := statusLeftX - gap - pillW
	py := 14

	drawFilledRoundedPill(img, px, py, pillW, pillH, colCoral)
	drawFilledCircle(img, px+pillH/2, py+pillH/2, dotR, colTextPrimary)
	DrawText(img, px+pillH-2, py+(pillH-8*scale)/2, scale, color.RGBA{0x0B, 0x11, 0x20, 0xFF}, label)
}

func drawNetplayBanner(img *image.RGBA, m layoutMetrics, st ViewState) {
	addr := st.NetplayAddr
	if addr == "" {
		addr = "127.0.0.1:55435"
	}
	title := fmt.Sprintf("NETPLAY READY -> CONNECT TO %s", addr)
	sub := fmt.Sprintf("FRIEND: %s   PRESS Y TO STOP", strings.ToUpper(truncateRunes(st.NetplayPeer, 12)))
	scale1, scale2 := 2, 2
	boxW, boxH := 760, 62
	if m.compact {
		scale1, scale2 = 1, 1
		boxW, boxH = m.w-32, 42
	}
	bx := (m.w - boxW) / 2
	by := m.stripTop - boxH - 18
	drawTranslucentRoundedRect(img, bx, by, boxW, boxH, 14, color.RGBA{0x09, 0x18, 0x26, 0xE6}, colTeal)
	DrawTextCentered(img, m.w/2, by+10, scale1, colTeal, title)
	DrawTextCentered(img, m.w/2, by+10+8*scale1+8, scale2, colTextMuted, sub)
}

func drawSetupOverlay(img *image.RGBA, m layoutMetrics, st ViewState) {
	cardW, cardH := 920, 480
	modPx := 7
	scaleTitle, scaleBody, scalePIN := 3, 2, 4
	if m.compact {
		cardW, cardH = m.w-32, m.h-68
		modPx = 4
		scaleTitle, scaleBody, scalePIN = 2, 1, 3
	}
	cx := (m.w - cardW) / 2
	cy := (m.h - cardH) / 2
	drawTranslucentRoundedRect(img, cx, cy, cardW, cardH, 20, color.RGBA{0x08, 0x0E, 0x1D, 0xEC}, colTeal)

	qr := st.SetupQR
	if qr == nil && st.SetupURL != "" {
		qr, _ = EncodeQR(st.SetupURL)
	}

	var qrSize int
	if qr != nil {
		for modPx > 2 && qr.RenderPixelWidth(modPx) > cardH-80 {
			modPx--
		}
		qrSize = qr.RenderPixelWidth(modPx)
	}
	qx := cx + 34
	qy := cy + (cardH-qrSize)/2
	if qr != nil {
		RenderQR(img, qr, qx, qy, modPx)
	}

	tx := qx + qrSize + 34
	if qr == nil {
		tx = cx + 40
	}
	if m.compact {
		tx = qx + qrSize + 18
	}

	ty := cy + 38
	DrawText(img, tx, ty, scaleTitle, colAmber, "ADMIN SETUP")
	ty += 8*scaleTitle + 18

	DrawText(img, tx, ty, scaleBody, colTextPrimary, "1. SCAN QR WITH PHONE CAMERA")
	ty += 8*scaleBody + 10
	DrawText(img, tx, ty, scaleBody, colTextMuted, truncateRunes(st.SetupURL, 34))
	ty += 8*scaleBody + 20

	if st.SetupPIN != "" {
		DrawText(img, tx, ty, scaleBody, colTeal, "WI-FI FRIEND PAIR PIN:")
		ty += 8*scaleBody + 8
		pinW := 180
		pinH := 52
		if m.compact {
			pinW = 128
			pinH = 38
		}
		drawTranslucentRoundedRect(img, tx, ty, pinW, pinH, 12, color.RGBA{0x13, 0x22, 0x3E, 0xFF}, colAmber)
		DrawText(img, tx+18, ty+(pinH-8*scalePIN)/2, scalePIN, colTextPrimary, st.SetupPIN)
		ty += pinH + 18
	}

	if st.SetupIPv6 != "" {
		DrawText(img, tx, ty, m.hintScale, colTextMuted, "MESH IPV6:")
		ty += 8*m.hintScale + 6
		maxRightW := (cx + cardW - 24) - tx
		ipv6Scale := 1
		if !m.compact && len([]rune(st.SetupIPv6))*16 <= maxRightW {
			ipv6Scale = 2
		}
		DrawText(img, tx, ty, ipv6Scale, colTextPrimary, st.SetupIPv6)
		ty += 8*ipv6Scale + 12
	}

	footer := "OPEN URL ON PHONE TO CONFIGURE"
	if st.SetupHasContacts {
		footer = "PRESS SELECT TO RETURN TO QUESTCALL"
	}
	DrawTextCentered(img, m.w/2, cy+cardH-26, m.hintScale, colTeal, footer)
}

func drawBottomStrip(img *image.RGBA, m layoutMetrics, st ViewState) {
	for dy := 0; dy < m.fadeH; dy++ {
		y := m.stripTop - m.fadeH + dy
		alpha := uint8((dy * 212) / m.fadeH)
		blendHorizontalLineRange(img, y, m.w, color.RGBA{0x08, 0x0C, 0x18, alpha})
	}
	for y := m.stripTop; y < m.h; y++ {
		blendHorizontalLineRange(img, y, m.w, color.RGBA{0x08, 0x0C, 0x18, 0xD4})
	}
	blendHorizontalLineRange(img, m.stripTop, m.w, color.RGBA{0xFF, 0xFF, 0xFF, 0x26})

	if len(st.Contacts) == 0 {
		DrawTextCentered(img, m.w/2, m.stripTop+48, m.titleScale, colTextMuted, "NO CONTACTS - PRESS SELECT")
		return
	}

	sel := st.Selected
	if sel < 0 || sel >= len(st.Contacts) {
		sel = 0
	}

	switch {
	case st.Recording:
		drawRecordingStrip(img, m, st.Contacts[sel], st.RecLevel, st.RecWaveform, st.RecPeaks, st.RecElapsed)
	case st.Playing:
		drawPlayingStrip(img, m, st.Contacts[sel], st.PlayProgress, st.Tick)
	default:
		drawContactCards(img, m, st.Contacts, sel, st.ClipMenuOpen && len(st.ClipMenuItems) > 0)
		hint := "< > SEL  UP/DN: CLIPS  A: TALK  B: PLAY  START: BACK"
		if st.Contacts[sel].IsHandheld && (st.Contacts[sel].Presence == "LAN" || st.Contacts[sel].Presence == "MESH") {
			hint = "< > SEL  UP/DN:CLIPS  A:TALK  B:PLAY  Y:NET  START:BACK"
		}
		if m.compact && len(hint) > 64 {
			hint = "< > SEL  UP/DN:CLIPS  A:TALK  B:PLAY  START:BACK"
		}
		DrawTextCentered(img, m.w/2, m.h-18, m.hintScale, color.RGBA{0x94, 0xA3, 0xB8, 0xFF}, hint)
	}
}

func drawClipMenuOverlay(img *image.RGBA, m layoutMetrics, st ViewState) {
	items := st.ClipMenuItems
	if len(items) == 0 {
		return
	}
	selIdx := st.ClipMenuSelected
	if selIdx < 0 {
		selIdx = 0
	} else if selIdx >= len(items) {
		selIdx = len(items) - 1
	}

	maxRows := 6
	panelW := 760
	headerH := 40
	rowH := 46
	rowGap := 6
	footerH := 26
	textScale := 2
	metaScale := 2
	newH, playH := 16, 16
	padX := 12
	if m.compact {
		maxRows = 5
		panelW = m.w - 36
		headerH = 30
		rowH = 34
		rowGap = 4
		footerH = 22
		textScale = 1
		metaScale = 1
		newH, playH = 14, 14
		padX = 8
	}

	start := 0
	end := len(items)
	if len(items) > maxRows {
		start = selIdx - maxRows/2
		if start < 0 {
			start = 0
		}
		end = start + maxRows
		if end > len(items) {
			end = len(items)
			start = end - maxRows
		}
	}
	visible := items[start:end]

	rowAreaH := len(visible)*rowH + (len(visible)-1)*rowGap
	panelH := headerH + rowAreaH + footerH + 8
	px := (m.w - panelW) / 2
	py := (m.stripTop - m.fadeH) - panelH - 10
	minY := 52
	if m.compact {
		minY = 42
	}
	if py < minY {
		py = minY
	}

	drawTranslucentRoundedRect(img, px, py, panelW, panelH, 16, color.RGBA{0x09, 0x11, 0x22, 0xEE}, colTeal)

	titleBase := strings.ToUpper(truncateRunes(strings.TrimSpace(st.ClipMenuTitle), 12))
	if titleBase == "" {
		titleBase = "VOICE"
	}
	title := fmt.Sprintf("%s CLIPS", titleBase)
	DrawText(img, px+padX+4, py+10, textScale, colTeal, title)

	rightHdr := fmt.Sprintf("%d/%d", selIdx+1, len(items))
	if start > 0 && end < len(items) {
		rightHdr = "MORE UP/DN " + rightHdr
	} else if start > 0 {
		rightHdr = "MORE UP " + rightHdr
	} else if end < len(items) {
		rightHdr = "MORE DN " + rightHdr
	}
	rwHdr, _ := MeasureText(metaScale, rightHdr)
	DrawText(img, px+panelW-padX-4-rwHdr, py+10, metaScale, colAmber, rightHdr)

	rowsTop := py + headerH
	rowX := px + padX
	rowW := panelW - 2*padX

	for i, item := range visible {
		absIdx := start + i
		ry := rowsTop + i*(rowH+rowGap)
		isCur := absIdx == selIdx

		rowBg := color.RGBA{0x12, 0x1C, 0x33, 0xCC}
		rowBorder := color.RGBA{0xFF, 0xFF, 0xFF, 0x20}
		labelCol := colTextMuted
		if isCur {
			rowBg = color.RGBA{0x1F, 0x2F, 0x52, 0xF2}
			rowBorder = colAmber
			labelCol = colTextPrimary
		} else if item.Unread {
			rowBg = color.RGBA{0x28, 0x15, 0x26, 0xDC}
			rowBorder = colCoral
			labelCol = colTextPrimary
		}
		drawTranslucentRoundedRect(img, rowX, ry, rowW, rowH, 10, rowBg, rowBorder)

		cursor := " "
		if isCur {
			cursor = ">"
		}
		DrawText(img, rowX+8, ry+(rowH-8*textScale)/2, textScale, colAmber, cursor)

		idxNum := item.Index
		if idxNum <= 0 {
			idxNum = absIdx + 1
		}
		sender := strings.ToUpper(strings.TrimSpace(item.Sender))
		var rowLabel string
		if sender != "" {
			maxSender := 10
			if m.compact {
				maxSender = 9
			}
			rowLabel = fmt.Sprintf("#%d %s", idxNum, truncateRunes(sender, maxSender))
		} else {
			rowLabel = fmt.Sprintf("CLIP #%d", idxNum)
		}
		curW, _ := MeasureText(textScale, "> ")
		DrawText(img, rowX+8+curW, ry+(rowH-8*textScale)/2, textScale, labelCol, rowLabel)

		// Right-aligned timestamp, duration, and status pills (NEW / PLAY).
		rightX := rowX + rowW - 10
		tsText := formatClipTimestamp(item.ReceivedAt, time.Now())
		tsW, _ := MeasureText(metaScale, tsText)
		rightX -= tsW
		DrawText(img, rightX, ry+(rowH-8*metaScale)/2, metaScale, colTextMuted, tsText)

		if item.DurationSec > 0 {
			durText := fmt.Sprintf("%dS", item.DurationSec)
			durW, _ := MeasureText(metaScale, durText)
			rightX -= 10 + durW
			DrawText(img, rightX, ry+(rowH-8*metaScale)/2, metaScale, colTeal, durText)
		}

		if item.Playing {
			pw := 42
			rightX -= 10 + pw
			drawPill(img, rightX, ry+(rowH-playH)/2, pw, playH, colGreen, color.RGBA{0x07, 0x16, 0x0C, 0xFF}, "PLAY", 1)
		}
		if item.Unread {
			nw := 34
			rightX -= 8 + nw
			drawPill(img, rightX, ry+(rowH-newH)/2, nw, newH, colCoral, color.RGBA{0x0B, 0x11, 0x20, 0xFF}, "NEW", 1)
		}
	}

	footerText := "UP/DN: SCROLL  B: PLAY  DOWN AT END: CLOSE"
	DrawTextCentered(img, m.w/2, py+panelH-footerH+6, 1, color.RGBA{0x94, 0xA3, 0xB8, 0xFF}, footerText)
}

func formatClipTimestamp(t, now time.Time) string {
	if t.IsZero() {
		return "--:--"
	}
	lt := t.Local()
	ln := now.Local()
	if lt.Year() == ln.Year() && lt.YearDay() == ln.YearDay() {
		return lt.Format("15:04")
	}
	return lt.Format("01/02 15:04")
}

func drawContactCards(img *image.RGBA, m layoutMetrics, contacts []ContactView, sel int, hideClipBadge bool) {
	maxVisible := m.maxVisible
	start := 0
	end := len(contacts)
	if len(contacts) > maxVisible {
		start = sel - maxVisible/2
		if start < 0 {
			start = 0
		}
		end = start + maxVisible
		if end > len(contacts) {
			end = len(contacts)
			start = end - maxVisible
		}
	}

	visible := contacts[start:end]
	cardW, cardH, gap := m.cardW, m.cardH, m.cardGap
	totalW := len(visible)*cardW + (len(visible)-1)*gap
	x0 := (m.w - totalW) / 2
	y0 := m.stripTop + 14
	if m.compact {
		y0 = m.stripTop + 10
	}

	if start > 0 {
		DrawText(img, x0-28, y0+cardH/2-10, m.titleScale, colTeal, "<")
	}
	if end < len(contacts) {
		DrawText(img, x0+totalW+12, y0+cardH/2-10, m.titleScale, colTeal, ">")
	}

	for i, c := range visible {
		absIdx := start + i
		cx := x0 + i*(cardW+gap)
		isSel := absIdx == sel

		bg := color.RGBA{0x11, 0x19, 0x2E, 0xAE}
		border := color.RGBA{0xFF, 0xFF, 0xFF, 0x28}
		nameCol := colTextMuted
		if isSel {
			bg = color.RGBA{0x1D, 0x2A, 0x4A, 0xDC}
			border = colAmber
			nameCol = colTextPrimary
		} else if c.Unread > 0 {
			bg = color.RGBA{0x2B, 0x16, 0x26, 0xCC}
			border = colCoral
			nameCol = colTextPrimary
		}

		drawTranslucentRoundedRect(img, cx, y0, cardW, cardH, 16, bg, border)
		if isSel {
			drawRoundedBorder(img, cx+1, y0+1, cardW-2, cardH-2, 15, colAmber)
		}

		avatarCenterX := cx + cardW/2
		avatarCenterY := y0 + cardH/2 - 14
		if c.Avatar != nil {
			blitCenteredScaled(img, c.Avatar, avatarCenterX, avatarCenterY, m.avatarSize)
		}
		if isSel {
			drawCircleRing(img, avatarCenterX, avatarCenterY, float64(m.avatarSize/2+4), 3, colAmber)
		} else if c.Unread > 0 {
			drawCircleRing(img, avatarCenterX, avatarCenterY, float64(m.avatarSize/2+3), 2, colCoral)
		}

		if c.IsGroup {
			grpLabel := fmt.Sprintf("GRP %d", c.GroupCount)
			tw, _ := MeasureText(1, grpLabel)
			drawPill(img, cx+8, y0+8, tw+12, 16, colTeal, color.RGBA{0x07, 0x16, 0x18, 0xFF}, grpLabel, 1)
		} else if c.IsHandheld {
			switch c.Presence {
			case "LAN":
				drawPill(img, cx+8, y0+8, 44, 16, colGreen, color.RGBA{0x07, 0x16, 0x0C, 0xFF}, "LAN", 1)
			case "MESH":
				drawPill(img, cx+8, y0+8, 48, 16, colTeal, color.RGBA{0x07, 0x16, 0x18, 0xFF}, "MESH", 1)
			default:
				drawFilledCircle(img, cx+14, y0+14, 4, color.RGBA{0x64, 0x74, 0x8B, 0xFF})
			}
		}

		if c.Unread > 0 {
			badge := fmt.Sprintf("%d", c.Unread)
			if c.Unread > 9 {
				badge = "9+"
			}
			countScale := m.bodyScale
			pillH := 22
			dotR := 4
			newH := 15
			if m.compact {
				countScale = 1
				pillH = 16
				dotR = 3
				newH = 14
			}
			bw, _ := MeasureText(countScale, badge)
			pw := pillH + bw + 4
			bx := cx + cardW - 6 - pw
			by := y0 + 6
			drawFilledRoundedPill(img, bx, by, pw, pillH, colCoral)
			drawFilledCircle(img, bx+pillH/2, by+pillH/2, dotR, colTextPrimary)
			DrawText(img, bx+pillH-2, by+(pillH-8*countScale)/2, countScale, color.RGBA{0x0B, 0x11, 0x20, 0xFF}, badge)

			nwTmp, _ := MeasureText(1, "NEW")
			nw := nwTmp + 10
			nx := cx + cardW - 6 - nw
			ny := by + pillH + 4
			drawPill(img, nx, ny, nw, newH, colAmber, color.RGBA{0x0B, 0x11, 0x20, 0xFF}, "NEW", 1)
		}

		name := strings.ToUpper(truncateRunes(c.Name, 9))
		nameY := y0 + cardH - 28
		if m.compact {
			nameY = y0 + cardH - 22
		}
		DrawTextCentered(img, avatarCenterX, nameY, m.bodyScale, nameCol, name)

		if isSel && c.ClipTotal > 0 && !hideClipBadge {
			idx := c.ClipIndex
			if idx <= 0 {
				idx = 1
			}
			clipLabel := fmt.Sprintf("CLIP %d/%d", idx, c.ClipTotal)
			if m.compact {
				clipLabel = fmt.Sprintf("%d/%d", idx, c.ClipTotal)
			}
			if c.IsGroup && strings.TrimSpace(c.ClipSender) != "" {
				if m.compact {
					clipLabel = fmt.Sprintf("%d/%d %s", idx, c.ClipTotal, strings.ToUpper(truncateRunes(c.ClipSender, 5)))
				} else {
					clipLabel = fmt.Sprintf("CLIP %d/%d %s", idx, c.ClipTotal, strings.ToUpper(truncateRunes(c.ClipSender, 6)))
				}
			}
			tw, _ := MeasureText(1, clipLabel)
			pw := tw + 12
			drawPill(img, avatarCenterX-pw/2, m.stripTop-6, pw, 16, colTeal, color.RGBA{0x07, 0x16, 0x18, 0xFF}, clipLabel, 1)
		}
	}
}

func drawRecordingStrip(img *image.RGBA, m layoutMetrics, c ContactView, level float32, bands, peaks []float32, elapsed time.Duration) {
	yCenter := m.stripTop + (m.h-m.stripTop)/2
	if c.Avatar != nil {
		blitCenteredScaled(img, c.Avatar, m.recAvatarX, yCenter, m.avatarSize)
	}
	pulse := 2 + int(3*level)
	drawCircleRing(img, m.recAvatarX, yCenter, float64(m.avatarSize/2+5+pulse), 4, colRed)

	DrawText(img, m.recTextX, yCenter-24, m.titleScale, colRed, "TALKING...")
	secs := int(elapsed.Seconds())
	maxChars := 9
	if m.compact {
		maxChars = 5
	}
	name := strings.ToUpper(truncateRunes(c.Name, maxChars))
	DrawText(img, m.recTextX, yCenter+10, m.bodyScale, colTextPrimary, name)
	DrawText(img, m.timerX, yCenter+10, m.bodyScale, colAmber, fmt.Sprintf("%d:%02d", secs/60, secs%60))

	barCount := m.barCount
	for i := 0; i < barCount; i++ {
		var lvl, pk float32
		if len(bands) > 0 {
			idx := (i * len(bands)) / barCount
			if idx >= len(bands) {
				idx = len(bands) - 1
			}
			lvl = bands[idx]
			if idx < len(peaks) {
				pk = peaks[idx]
			}
		}
		if lvl < 0 {
			lvl = 0
		} else if lvl > 1 {
			lvl = 1
		}
		if pk < lvl {
			pk = lvl
		} else if pk > 1 {
			pk = 1
		}

		x := m.barX + i*(m.barW+m.barGap)
		if lvl < 0.025 {
			fillRectOpaque(img, x, m.barBaseY-4, m.barW, 4, color.RGBA{0x47, 0x55, 0x69, 0xFF})
		} else {
			h := 6 + int(lvl*float32(m.barMaxH-6))
			if h > m.barMaxH {
				h = m.barMaxH
			}
			yTop := m.barBaseY - h
			for py := yTop; py < m.barBaseY; py++ {
				frac := float64(m.barBaseY-py) / float64(m.barMaxH)
				col := colCoral
				if frac >= 0.65 {
					col = colAmber
				} else if frac >= 0.32 {
					col = colRed
				}
				fillRectOpaque(img, x, py, m.barW, 1, col)
			}
		}

		if pk >= 0.04 {
			ph := 6 + int(pk*float32(m.barMaxH-6))
			if ph > m.barMaxH {
				ph = m.barMaxH
			}
			capY := m.barBaseY - ph - 4
			if capY < m.stripTop+18 {
				capY = m.stripTop + 18
			}
			fillRectOpaque(img, x, capY, m.barW, 3, color.RGBA{0xFB, 0xBF, 0x24, 0xFF})
		}
	}
}

func drawPlayingStrip(img *image.RGBA, m layoutMetrics, c ContactView, progress float32, tick int) {
	yCenter := m.stripTop + (m.h-m.stripTop)/2
	if c.Avatar != nil {
		blitCenteredScaled(img, c.Avatar, m.recAvatarX, yCenter, m.avatarSize)
	}
	pulse := int(2 + 2*math.Sin(float64(tick)*0.35))
	drawCircleRing(img, m.recAvatarX, yCenter, float64(m.avatarSize/2+5+pulse), 4, colGreen)

	DrawText(img, m.recTextX, yCenter-24, m.titleScale, colGreen, "PLAYING...")
	nameLimit := 9
	if m.compact {
		nameLimit = 5
	}
	playLabel := c.Name
	if c.IsGroup && strings.TrimSpace(c.ClipSender) != "" {
		playLabel = c.ClipSender
	}
	DrawText(img, m.recTextX, yCenter+10, m.bodyScale, colTextPrimary, strings.ToUpper(truncateRunes(playLabel, nameLimit)))
	if c.ClipTotal > 0 {
		idx := c.ClipIndex
		if idx <= 0 {
			idx = 1
		}
		DrawText(img, m.timerX, yCenter+10, m.bodyScale, colTeal, fmt.Sprintf("%d/%d", idx, c.ClipTotal))
	}

	barX := m.barX - 10
	barW := m.w - barX - 40
	if m.compact {
		barX = m.barX
		barW = m.w - barX - 24
	}
	drawProgressBar(img, barX, yCenter-9, barW, 18, progress, color.RGBA{0x1E, 0x29, 0x3B, 0xFF}, colGreen)
}

func truncateRunes(s string, maxLen int) string {
	r := []rune(s)
	if len(r) <= maxLen {
		return s
	}
	return string(r[:maxLen])
}

func blendHorizontalLineRange(img *image.RGBA, y, w int, src color.RGBA) {
	if y < 0 || y >= img.Bounds().Dy() || src.A == 0 {
		return
	}
	if w > img.Bounds().Dx() {
		w = img.Bounds().Dx()
	}
	a := uint16(src.A)
	inv := 255 - a
	rowOff := y * img.Stride
	for x := 0; x < w; x++ {
		off := rowOff + x*4
		img.Pix[off+0] = uint8((uint16(src.R)*a + uint16(img.Pix[off+0])*inv) / 255)
		img.Pix[off+1] = uint8((uint16(src.G)*a + uint16(img.Pix[off+1])*inv) / 255)
		img.Pix[off+2] = uint8((uint16(src.B)*a + uint16(img.Pix[off+2])*inv) / 255)
		img.Pix[off+3] = 0xFF
	}
}

func drawTranslucentRoundedRect(img *image.RGBA, x, y, w, h, r int, fill, border color.RGBA) {
	for py := 0; py < h; py++ {
		for px := 0; px < w; px++ {
			if !inRoundedRect(px, py, w, h, r) {
				continue
			}
			blendPixelSafe(img, x+px, y+py, fill)
		}
	}
	if border.A > 0 {
		drawRoundedBorder(img, x, y, w, h, r, border)
	}
}

func drawRoundedBorder(img *image.RGBA, x, y, w, h, r int, border color.RGBA) {
	for py := 0; py < h; py++ {
		for px := 0; px < w; px++ {
			if !inRoundedRect(px, py, w, h, r) {
				continue
			}
			isEdge := !inRoundedRect(px-1, py, w, h, r) ||
				!inRoundedRect(px+1, py, w, h, r) ||
				!inRoundedRect(px, py-1, w, h, r) ||
				!inRoundedRect(px, py+1, w, h, r)
			if isEdge {
				blendPixelSafe(img, x+px, y+py, border)
			}
		}
	}
}

func inRoundedRect(px, py, w, h, r int) bool {
	if px < 0 || py < 0 || px >= w || py >= h {
		return false
	}
	if px < r && py < r && math.Hypot(float64(r-px), float64(r-py)) > float64(r) {
		return false
	}
	if px >= w-r && py < r && math.Hypot(float64(px-(w-r-1)), float64(r-py)) > float64(r) {
		return false
	}
	if px < r && py >= h-r && math.Hypot(float64(r-px), float64(py-(h-r-1))) > float64(r) {
		return false
	}
	if px >= w-r && py >= h-r && math.Hypot(float64(px-(w-r-1)), float64(py-(h-r-1))) > float64(r) {
		return false
	}
	return true
}

func drawFilledRoundedPill(img *image.RGBA, x, y, w, h int, bg color.RGBA) {
	r := h / 2
	for py := 0; py < h; py++ {
		for px := 0; px < w; px++ {
			if inRoundedRect(px, py, w, h, r) {
				setPixelSafe(img, x+px, y+py, bg)
			}
		}
	}
}

func drawPill(img *image.RGBA, x, y, w, h int, bg, fg color.RGBA, text string, scale int) {
	drawFilledRoundedPill(img, x, y, w, h, bg)
	tw, th := MeasureText(scale, text)
	DrawText(img, x+(w-tw)/2, y+(h-th)/2, scale, fg, text)
}

func drawProgressBar(img *image.RGBA, x, y, w, h int, progress float32, bg, fg color.RGBA) {
	fillRectOpaque(img, x, y, w, h, bg)
	if progress < 0 {
		progress = 0
	}
	if progress > 1 {
		progress = 1
	}
	fw := int(float32(w) * progress)
	fillRectOpaque(img, x, y, fw, h, fg)
}

func drawCircleRing(img *image.RGBA, cx, cy int, outerR float64, thickness int, col color.RGBA) {
	innerR := outerR - float64(thickness)
	minY := cy - int(outerR) - 2
	maxY := cy + int(outerR) + 2
	minX := cx - int(outerR) - 2
	maxX := cx + int(outerR) + 2

	for y := minY; y <= maxY; y++ {
		for x := minX; x <= maxX; x++ {
			d := math.Hypot(float64(x-cx), float64(y-cy))
			if d <= outerR && d >= innerR {
				blendPixelSafe(img, x, y, col)
			}
		}
	}
}

func drawFilledCircle(img *image.RGBA, cx, cy, r int, col color.RGBA) {
	rf := float64(r)
	for dy := -r; dy <= r; dy++ {
		for dx := -r; dx <= r; dx++ {
			if math.Hypot(float64(dx), float64(dy)) <= rf {
				blendPixelSafe(img, cx+dx, cy+dy, col)
			}
		}
	}
}

func blitCenteredScaled(dst, src *image.RGBA, cx, cy, targetSize int) {
	sb := src.Bounds()
	sw, sh := sb.Dx(), sb.Dy()
	if sw == 0 || sh == 0 {
		return
	}
	if targetSize <= 0 || sw == targetSize {
		sx0 := cx - sw/2
		sy0 := cy - sh/2
		for y := 0; y < sh; y++ {
			for x := 0; x < sw; x++ {
				c := src.RGBAAt(sb.Min.X+x, sb.Min.Y+y)
				if c.A != 0 {
					blendPixelSafe(dst, sx0+x, sy0+y, c)
				}
			}
		}
		return
	}
	sx0 := cx - targetSize/2
	sy0 := cy - targetSize/2
	for y := 0; y < targetSize; y++ {
		sy := sb.Min.Y + (y*sh)/targetSize
		for x := 0; x < targetSize; x++ {
			sx := sb.Min.X + (x*sw)/targetSize
			c := src.RGBAAt(sx, sy)
			if c.A != 0 {
				blendPixelSafe(dst, sx0+x, sy0+y, c)
			}
		}
	}
}

func fillRectOpaque(img *image.RGBA, x, y, w, h int, col color.RGBA) {
	b := img.Bounds()
	x0, y0 := max(x, b.Min.X), max(y, b.Min.Y)
	x1, y1 := min(x+w, b.Max.X), min(y+h, b.Max.Y)
	for py := y0; py < y1; py++ {
		for px := x0; px < x1; px++ {
			img.SetRGBA(px, py, col)
		}
	}
}

func setPixelSafe(img *image.RGBA, x, y int, col color.RGBA) {
	if image.Pt(x, y).In(img.Bounds()) {
		img.SetRGBA(x, y, col)
	}
}

func blendPixelSafe(img *image.RGBA, x, y int, src color.RGBA) {
	if !image.Pt(x, y).In(img.Bounds()) || src.A == 0 {
		return
	}
	if src.A == 255 {
		img.SetRGBA(x, y, src)
		return
	}
	dst := img.RGBAAt(x, y)
	a := uint16(src.A)
	inv := 255 - a
	img.SetRGBA(x, y, color.RGBA{
		R: uint8((uint16(src.R)*a + uint16(dst.R)*inv) / 255),
		G: uint8((uint16(src.G)*a + uint16(dst.G)*inv) / 255),
		B: uint8((uint16(src.B)*a + uint16(dst.B)*inv) / 255),
		A: 0xFF,
	})
}

func lerpColor(a, b color.RGBA, t float64) color.RGBA {
	if t < 0 {
		t = 0
	}
	if t > 1 {
		t = 1
	}
	return color.RGBA{
		R: uint8(float64(a.R) + (float64(b.R)-float64(a.R))*t),
		G: uint8(float64(a.G) + (float64(b.G)-float64(a.G))*t),
		B: uint8(float64(a.B) + (float64(b.B)-float64(a.B))*t),
		A: 0xFF,
	}
}

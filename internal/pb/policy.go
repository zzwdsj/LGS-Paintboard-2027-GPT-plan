package pb

import "time"

// Policy is the runtime-tunable part of a bot configuration. The admin UI can
// change it while the bot is running; zero fields mean "keep the current value".
type Policy struct {
	MaxTokens    int     `json:"max_tokens"`     // active drawing pool size, 0 = unlimited; access-key tokens are picked first
	Scale        float64 `json:"scale"`          // initial scale factor (below 1 shrinks)
	MaxScale     float64 `json:"max_scale"`      // upper bound for the automatic scale
	PxPerToken   int     `json:"px_per_token"`   // foreground pixels one token should hold
	MoveEverySec int     `json:"move_every_sec"` // 0 = never relocate
	MoveBadRatio float64 `json:"move_bad_ratio"` // overwrite ratio that triggers a move
	MoveStep     int     `json:"move_step"`      // placement search grid in pixels
	MoveMargin   int     `json:"move_margin"`    // placement margin from the board edge
	CaptionScale float64 `json:"caption_scale"`  // on-canvas caption font multiplier, 0 = keep
}

// Policy returns the current runtime policy.
func (b *Bot) Policy() Policy {
	b.mu.Lock()
	defer b.mu.Unlock()
	maxScale := b.cfg.MaxScale
	if maxScale < b.cfg.Scale {
		maxScale = b.cfg.Scale
	}
	return Policy{
		MaxTokens:    b.limit,
		Scale:        b.cfg.Scale,
		MaxScale:     maxScale,
		PxPerToken:   b.cfg.PxPerToken,
		MoveEverySec: int(b.cfg.MoveEvery.Seconds()),
		MoveBadRatio: b.cfg.MoveBadRatio,
		MoveStep:     b.cfg.MoveStep,
		MoveMargin:   b.cfg.MoveMargin,
		CaptionScale: b.cfg.CaptionScale,
	}
}

// SetPolicy applies a runtime policy change. Values that are zero are ignored
// so the admin form can submit a partial update. Editing the scale only changes
// the configured baseline: the target is rebuilt by the automatic sizing pass
// once the token count has settled, so one admin edit cannot cause repeated
// rebuilds.
func (b *Bot) SetPolicy(p Policy) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if p.MaxTokens >= 0 {
		b.limit = p.MaxTokens
		b.reselectLocked()
	}
	if p.MaxScale > 0 {
		b.cfg.MaxScale = p.MaxScale
		if b.cfg.MaxScale < b.cfg.Scale {
			b.cfg.MaxScale = b.cfg.Scale
		}
	}
	if p.Scale > 0 {
		if b.cfg.Scale != p.Scale {
			b.cfg.Scale = p.Scale
			b.nextResize = time.Now()
		}
	}
	if p.PxPerToken >= 0 {
		b.cfg.PxPerToken = p.PxPerToken
	}
	if p.MoveEverySec >= 0 {
		b.cfg.MoveEvery = time.Duration(p.MoveEverySec) * time.Second
	}
	if p.MoveBadRatio > 0 {
		b.cfg.MoveBadRatio = p.MoveBadRatio
	}
	if p.MoveStep > 0 {
		b.cfg.MoveStep = p.MoveStep
	}
	if p.MoveMargin > 0 {
		b.cfg.MoveMargin = p.MoveMargin
	}
	if p.CaptionScale > 0 {
		b.cfg.CaptionScale = p.CaptionScale
	}
	b.nextResize = time.Now()
}

// RemoveToken drops a token from the drawing pool. Binding state is server-side
// per connection, so dropping it locally is enough. It returns false when the
// token was not registered.
func (b *Bot) RemoveToken(secret [16]byte) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	for i, tk := range b.pool {
		if tk.Secret != secret {
			continue
		}
		b.pool = append(b.pool[:i], b.pool[i+1:]...)
		// reselect drops it from bySlot and promotes the next token if the
		// pool was capped.
		b.reselectLocked()
		return true
	}
	return false
}

// Active reports whether the token currently takes part in painting.
func (b *Bot) Active(secret [16]byte) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, tk := range b.toks {
		if tk.Secret == secret {
			return true
		}
	}
	return false
}

// PoolSize reports how many tokens are registered and how many are active.
func (b *Bot) PoolSize() (all, active int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.pool), len(b.toks)
}

// HasToken reports whether the token is registered (active or not).
func (b *Bot) HasToken(secret [16]byte) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, tk := range b.pool {
		if tk.Secret == secret {
			return true
		}
	}
	return false
}

package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
)

func (e *Engine) workflow(ctx context.Context, s Settings, task string) (string, error) {
	switch s.Mode {
	case "discuss":
		return e.discuss(ctx, s, task)
	case "race":
		return e.runRace(ctx, s, task)
	}
	return e.build(ctx, s, task)
}

const (
	thrift = "Both of you work within the user's usage limits, so do only what the request needs: open only the files that matter, " +
		"do not read or check the same thing twice, and do not add extras nobody asked for. " +
		"Nobody can approve commands while you work.\n\n"

	pictureRules = "You can show the user pictures of the work when seeing it helps more than words, such as a finished page or a choice between designs. " +
		"Put either of these on a line of its own, with a path inside the project folder:\n" +
		"SHOW PAGE: index.html (Pairwren opens this HTML page in a browser and shows the user a picture of it)\n" +
		"SHOW PICTURE: images/logo.png (an existing PNG, JPEG, GIF, WebP or SVG file)\n" +
		"When you build or change something with an HTML page, show the page when you are done. Pairwren then also tells you if the browser reports errors, " +
		"so do not test pages in a browser yourself. The user plays with the page in Pairwren's preview, which opens by itself. " +
		"The page also has to work when its file is opened directly, so unless the project has its own server or build, use classic scripts instead of ES modules, and do not fetch local files. " +
		"The preview has no internet access apart from well-known libraries and fonts.\n\n"

	report = "Finish with a short report for the user in plain words, at most six lines: what they have now, how to use it, and anything important that you could not check. " + opens + ideas

	opens = "If you made a page, it opens by itself next to your report, so leave out how to open it and that you did not try it in a browser."

	ideas = " Then add up to three lines that start with NEXT: and suggest what the user could ask for next, each in a few words the user could send as they are, such as NEXT: Add a high score list"
)

func intro(self string) string {
	return fmt.Sprintf("You are %s, working with %s, another AI model, on the project in the current folder. "+
		"A program called Pairwren passes messages between you. Judge your partner's points on their merits: "+
		"agree when they are right and say why when they are not. Keep messages short and specific. ",
		displayName(self), displayName(other(self))) + thrift +
		fmt.Sprintf("You can ask one question at a time, of the user or of %s. Ask when the answer would change what you do and the request and the project do not settle it, "+
			"such as a choice of look, scope or behaviour that belongs to the user. Do not ask for permission to go on. "+
			"To ask, stop working and end your message with one of these, and nothing after it:\n"+
			"ASK USER: your question\n- a suggested answer\n- another suggested answer\n"+
			"or\nASK PARTNER: your question\n"+
			"Suggested answers are optional, short, and at most four. You will get the answer and then carry on. "+
			"The user may also send messages while you work. Follow them, as they come from the person you both work for.\n\n",
			displayName(other(self))) + pictureRules
}

// reminder replaces the intro for an agent that has it in its session.
const reminder = "The rules from earlier in this conversation still apply, including ASK USER:, ASK PARTNER:, SHOW PAGE: and SHOW PICTURE:.\n\n"

// brief is what an agent has to know before a task.
func (e *Engine) brief(ctx context.Context, s Settings, agent string) string {
	at := e.workplace(ctx, s)
	e.mu.Lock()
	defer e.mu.Unlock()
	if id := at.sessions[agent]; id != "" && id == e.briefed[agent] {
		return reminder
	}
	return intro(agent)
}

func (e *Engine) build(ctx context.Context, s Settings, task string) (string, error) {
	lead, partner := s.Lead, other(s.Lead)
	leadName, partnerName := displayName(lead), displayName(partner)
	request := quote("The user's request", task)

	job := e.brief(ctx, s, lead) + "You lead this task." + request + "Look at what you need in the project, then do the work in the project folder. " + report
	briefed := s.PlanFirst // the reviewer
	if s.PlanFirst {
		brief, err := e.checkedPlan(ctx, s, lead, partner, request)
		if err != nil {
			return e.takeOver(ctx, s, request, "", err)
		}
		job = brief + report
	}
	work, err := e.work(ctx, s, lead, "Build", job)
	if err != nil {
		return e.takeOver(ctx, s, request, "", err)
	}
	for limit, round := s.Rounds, 1; ; round++ {
		if limit == 0 || round == 1 && e.nothingToReview(ctx) {
			// Only a message that the lead has not seen yet is left to handle.
			for e.hasNotes(lead) {
				if work, err = e.work(ctx, s, lead, "Continue", "The user added something. Take care of it. Finish by telling the user in plain words what you changed, in at most six lines."+ideas); err != nil {
					return e.takeOver(ctx, s, request, "", err)
				}
			}
			if limit == 0 || e.nothingToReview(ctx) {
				if e.nothingToReview(ctx) {
					return leadName + " is done. No files changed.", nil
				}
				return leadName + " is done.", nil
			}
		}
		reviewer := ""
		if !briefed {
			reviewer, briefed = e.brief(ctx, s, partner)+leadName+" leads this task and you review it."+request, true
		}
		review, err := e.turn(ctx, s, partner, reviewTitle(round, limit),
			reviewer+leadName+" has done this work:"+quote(leadName+"'s report", work.Text)+e.whatChanged(ctx, s, work)+e.whatItLooksLike(partner, work.Views)+
				"\n\nCheck this against the user's request. Do not change any files. "+
				"List only problems that break the request or would trouble the user, with file names. Matters of taste are not a reason for another round.\n\n"+
				"End with exactly one of these as the last line:\nVERDICT: APPROVED\nVERDICT: CHANGES NEEDED", false)
		var out limitError
		if errors.As(err, &out) {
			return fmt.Sprintf("%s is done. %s could not review the work, because it has reached its usage limit%s.", leadName, partnerName, e.until(partner)), nil
		}
		if err != nil {
			return "", err
		}
		// A message from the user that the lead has not seen always gets handled,
		// even after an approval or at the limit.
		if e.hasNotes(lead) && (approved(review.Text) || round == limit) {
			limit = round + 1
		} else if approved(review.Text) {
			return partnerName + " approved " + leadName + "'s work.", nil
		} else if round == limit {
			return fmt.Sprintf("Review limit reached. %s's last review still has open points, so read it before you use the result. Send a message to keep going.", partnerName), nil
		}
		notes := partnerName + " reviewed your work:" + quote(partnerName+"'s review", review.Text)
		work, err = e.work(ctx, s, lead, "Fix", notes+
			"Fix the points you agree with. For any you disagree with, say why in a line. Finish by telling the user in plain words what you changed, in at most six lines."+ideas)
		if err != nil {
			return e.takeOver(ctx, s, request, notes, err)
		}
	}
}

func reviewTitle(round, limit int) string {
	if limit == 1 {
		return "Review"
	}
	return fmt.Sprintf("Review %d of %d", round, limit)
}

// nothingToReview is true when the build so far changed no files, for example
// because the user only asked something.
func (e *Engine) nothingToReview(ctx context.Context) bool {
	r := recorderOf(ctx)
	return r.known() && len(r.changed()) == 0
}

// work runs a step that changes files, and opens the page it changed. If the
// browser reports errors, the agent gets one chance to fix them. That is cheaper
// than a review that finds the same.
func (e *Engine) work(ctx context.Context, s Settings, agent, title, prompt string) (Result, error) {
	res, err := e.turn(ctx, s, agent, title, prompt, true)
	if err != nil {
		return res, err
	}
	e.suggest(res.Ideas)
	res.Views = e.views(ctx, s, agent, res)
	found := problems(res.Views)
	if found == "" {
		return res, nil
	}
	fix, err := e.turn(ctx, s, agent, "Fix", "Pairwren opened the page in a browser, without clicking anything, and the browser reported errors:"+quote("Errors", found)+
		"Find the cause and fix it. Finish by saying what was wrong, in at most four lines, and show the page again.", true)
	if err != nil {
		return res, err
	}
	e.suggest(fix.Ideas)
	fix.Views = e.views(ctx, s, agent, fix)
	fix.Text = strings.TrimSpace(res.Text + "\n\nThen fixed errors the browser reported:\n" + fix.Text)
	fix.Files = merge(res.Files, fix.Files)
	if fix.Ideas == nil {
		fix.Ideas = res.Ideas
	}
	return fix, nil
}

// suggest remembers what the user could ask for next, until the run ends.
func (e *Engine) suggest(next []string) {
	if next != nil {
		e.mu.Lock()
		e.ideas = next
		e.mu.Unlock()
	}
}

const maxDiffInPrompt = 14000

// whatChanged tells the reviewer what to look at. A small change is included as
// a whole, which saves the reviewer from opening files one by one.
func (e *Engine) whatChanged(ctx context.Context, s Settings, work Result) string {
	r := recorderOf(ctx)
	if !r.known() {
		if len(work.Files) == 0 {
			return "No file edits were recorded, so check the project itself."
		}
		return "Read the files it edited:\n- " + strings.Join(work.Files, "\n- ")
	}
	from, since := r.seen, "Since your last review, it changed"
	if from.Files == nil {
		from, since = r.c.Before, "It changed"
	}
	r.seen = r.c.After
	paths := differing(from, r.c.After)
	if len(paths) == 0 {
		return since + " no files."
	}
	changes := e.undo.changes(s.Dir, from, r.c.After, paths)
	if text := unified(changes, maxDiffInPrompt); text != "" {
		return since + " " + count(len(paths), "file") + ". This is the whole change, so open other files only where you need them to judge it:" + quote("Changes", text)
	}
	list := ""
	for i, c := range changes {
		if i == 40 {
			list += fmt.Sprintf("\n- and %d more", len(changes)-i)
			break
		}
		list += "\n- " + c.Path + " (" + c.words() + ")"
	}
	return since + " these files. Read what you need of them:" + list
}

// until says when an account can be used again, if that is known.
func (e *Engine) until(agent string) string {
	e.mu.Lock()
	defer e.mu.Unlock()
	if l := e.meter.last[agent]; l != nil && l.Percent >= 95 && l.Resets > time.Now().Unix() {
		return " until " + time.Unix(l.Resets, 0).Format("15:04")
	}
	return ""
}

// takeOver lets the partner finish when the lead has no usage left. Any other
// error goes back as it is.
func (e *Engine) takeOver(ctx context.Context, s Settings, request, notes string, err error) (string, error) {
	var out limitError
	if !errors.As(err, &out) || out.agent != s.Lead {
		return "", err
	}
	partner := other(s.Lead)
	leadName, partnerName := displayName(s.Lead), displayName(partner)
	yes := "Let " + partnerName + " take over"
	answer, err := e.ask(ctx, Event{Type: "ask", Agent: partner, To: "user", Pause: true, Options: []string{yes, "Stop here"},
		Text: fmt.Sprintf("%s has reached its usage limit%s. The work so far is in the folder. %s can take over and finish the job.", leadName, e.until(s.Lead), partnerName)})
	if err != nil {
		return "", err
	}
	if strings.EqualFold(strings.TrimSpace(answer), "Stop here") {
		return leadName + " has reached its usage limit. The work so far is in the folder. Send a message to go on.", nil
	}
	if !strings.EqualFold(strings.TrimSpace(answer), yes) {
		e.tell(partner, "The user says: "+answer)
	}
	brief := e.brief(ctx, s, partner) + leadName + " worked on this task and has now reached its usage limit, so you take it over." + request
	if said := e.said(s.Lead, 4000); said != "" {
		brief += "What " + leadName + " said about it so far:" + quote(leadName, said)
	}
	if notes != "" {
		brief += "You reviewed that work before. These points may still be open:" + quote("Review", notes)
	}
	if r := recorderOf(ctx); r.known() {
		if files := r.changed(); len(files) > 0 {
			brief += "Files it changed so far:\n- " + strings.Join(files[:min(len(files), 40)], "\n- ") + "\n\n"
		} else {
			brief += "It has not changed any files yet.\n\n"
		}
	}
	_, err = e.work(ctx, s, partner, "Take over", brief+"Look at what is there and finish the job in the project folder. Nobody reviews it after you, so check it yourself. "+report)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%s finished the job. %s did not review it, because it has reached its usage limit.", partnerName, leadName), nil
}

// said collects what an agent wrote in this run, the latest part of it if long.
func (e *Engine) said(agent string, most int) string {
	e.mu.Lock()
	defer e.mu.Unlock()
	var out string
	for i := len(e.history) - 1; i >= 0 && e.history[i].Type != "user"; i-- {
		if ev := e.history[i]; ev.Type == "text" && ev.Agent == agent && len(out)+len(ev.Text) < most {
			out = ev.Text + "\n\n" + out
		}
	}
	return strings.TrimSpace(out)
}

// checkedPlan is the optional start of a build. It returns the beginning of the
// lead's next prompt.
func (e *Engine) checkedPlan(ctx context.Context, s Settings, lead, partner, request string) (string, error) {
	leadName, partnerName := displayName(lead), displayName(partner)
	plan, err := e.turn(ctx, s, lead, "Plan", e.brief(ctx, s, lead)+"You lead this task."+request+
		"Look at the project and write a short plan, at most 15 lines. Do not change any files yet.", false)
	if err != nil {
		return "", err
	}
	critique, err := e.turn(ctx, s, partner, "Check the plan", e.brief(ctx, s, partner)+leadName+" leads this task and you review it."+request+
		"Here is the plan:"+quote(leadName+"'s plan", plan.Text)+
		"Look at the project and say what is wrong, risky or missing in the plan. If it is good, say so in one line. Do not change any files.", false)
	var out limitError
	if errors.As(err, &out) {
		return partnerName + " cannot check the plan, because it has reached its usage limit. Now do the work in the project folder. ", nil
	}
	if err != nil {
		return "", err
	}
	return partnerName + " reviewed your plan:" + quote(partnerName+"'s review", critique.Text) +
		"Now do the work in the project folder, taking on the points you agree with. ", nil
}

func (e *Engine) discuss(ctx context.Context, s Settings, task string) (string, error) {
	msg, err := e.discussion(ctx, s, task)
	var out limitError
	if errors.As(err, &out) {
		return fmt.Sprintf("The discussion ended early, because %s has reached its usage limit%s.", displayName(out.agent), e.until(out.agent)), nil
	}
	return msg, err
}

func (e *Engine) discussion(ctx context.Context, s Settings, task string) (string, error) {
	lead, partner := s.Lead, other(s.Lead)
	rounds := max(s.Rounds, 1)
	request := quote("The user's request", task)
	rules := "This is a discussion: do not change any files."
	last, err := e.turn(ctx, s, lead, "Opening view", e.brief(ctx, s, lead)+rules+request+"Give your view.", false)
	if err != nil {
		return "", err
	}
	for round := 1; round <= rounds; round++ {
		prompt := displayName(lead) + " says:" + quote(displayName(lead), last.Text) + "Reply: what do you agree with, what would you change, and why?"
		if round == 1 {
			prompt = e.brief(ctx, s, partner) + rules + request + prompt
		}
		if last, err = e.turn(ctx, s, partner, "Reply", prompt, false); err != nil {
			return "", err
		}
		title, ask := "Reply", "Reply to these points."
		if round == rounds {
			title, ask = "Conclusion", "Write the conclusion for the user: the answer, what you both agree on, and any point still in dispute."
		}
		if last, err = e.turn(ctx, s, lead, title, displayName(partner)+" says:"+quote(displayName(partner), last.Text)+ask, false); err != nil {
			return "", err
		}
	}
	for e.hasNotes(lead) {
		if last, err = e.turn(ctx, s, lead, "Reply", "The user added something. Reply to it, taking the discussion into account.", false); err != nil {
			return "", err
		}
	}
	return "Discussion finished.", nil
}

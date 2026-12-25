import json, os, queue, re, sys, threading, time
HERE = os.path.dirname(os.path.abspath(__file__))
SPEED = float(os.environ.get('FAKE_SPEED', '1'))
def wait(s): time.sleep(s * SPEED)
def out(v): sys.stdout.write(json.dumps(v) + '\n'); sys.stdout.flush()
def page(n): return open(HERE + '/pages/' + n, encoding='utf-8').read()
def log(*a):
    if os.environ.get('FAKE_LOG'): open(os.environ['FAKE_LOG'], 'a').write(' '.join(map(str, a)) + '\n')

inbox = queue.Queue()
def reader():
    for line in sys.stdin: inbox.put(json.loads(line))
    inbox.put(None)
threading.Thread(target=reader, daemon=True).start()

def used(who):
    d = os.environ.get('XDG_CONFIG_HOME', '/tmp'); f = f'{d}/used-{who}'
    n = float(open(f).read()) if os.path.exists(f) else {'claude': 12, 'codex': 7}[who]
    open(f, 'w').write(str(n + float(os.environ.get('FAKE_STEP', '1'))))
    return n

def user_part(p):
    m = re.findall(r"--- The user's request ---\n(.*?)\n--- end ---", p, re.S) # the last one, because news of earlier work comes first
    return m[-1] if m else ''

# plan gives what an agent does with a prompt, as (kind, value) pairs:
# say, read, write (path, text), edit (path, old, new), run, think, end (the last message), fail, error
def plan(who, p, heard):
    ask = user_part(p)
    if os.path.exists('index.html'): now = open('index.html', encoding='utf-8').read()
    else: now = ''
    if 'CRASH' in ask: yield 'fail', 'The connection was lost.'; return
    if 'LIMIT' in ask and who == 'claude': yield 'limit', "You've hit your session limit"; return
    if 'in a race with' in p or 'The user tried both versions' in p:
        yield 'think', 'Choosing a look'; wait(.8)
        if 'RACEFAIL' in ask and who == 'codex': yield 'fail', 'The model is not available.'; return
        name = 'year-a.html' if who == 'claude' else 'year-b.html'
        text = page(name)
        if 'The user tried both' in p: text = text.replace('Until the new year', 'So close now').replace('Days to go', 'Sleeps left')
        if 'RACEBUG' in ask and who == 'codex' : text = text.replace('clock();', 'clok();', 1)
        yield 'write', ('index.html', text)
        yield 'end', {'claude': 'A night sky with fireworks and four large golden numbers. It counts days, hours, minutes and seconds, and works on a phone too.\n\nSHOW PAGE: index.html\n\nNEXT: Add sound to the fireworks\nNEXT: Let me type in another date',
                      'codex': 'A bright poster with one huge number: the days that are left. The bar shows how much of the year has gone.\n\nSHOW PAGE: index.html\n\nNEXT: Rain confetti at midnight\nNEXT: Add a button to share it'}[who]
        return
    if 'the browser reported errors' in p:
        yield 'edit', ('index.html', 'nope();', '')
        yield 'end', 'A call to a function that does not exist. It is gone now.\n\nSHOW PAGE: index.html'; return
    if 'write a short plan' in p: yield 'end', 'I looked at the folder. It is empty, so the look is up to you.\n\nASK USER: Which style should the game have?\n- Clean and light\n- Dark with neon marks\n- Hand-drawn'; return
    if 'answered your question' in p: yield 'end', '## Plan\n\n1. **Page:** one `index.html` file\n2. **Board:** a grid on a canvas\n\n```html\n<canvas id="field"></canvas>\n```\n\nThat is all it needs.'; return
    if 'Here is the plan' in p: yield 'end', 'The plan is good. Keep the best score, too.'; return
    if 'reviewed your work' in p:
        yield 'read', 'index.html'
        if 'let turned' not in now:
            yield 'edit', ('index.html', "let snake, way, next, food, timer, points;", "let snake, way, next, food, timer, points, turned;")
            yield 'edit', ('index.html', "  way = next;\n", "  way = next; turned = false;\n")
            yield 'edit', ('index.html', "if (to[0] !== -way[0] || to[1] !== -way[1]) next = to }", "if (!turned && (to[0] !== -way[0] || to[1] !== -way[1])) { next = to; turned = true } }")
        yield 'end', 'Right, that was a bug. The snake now takes one turn per step, so it cannot fold back into itself.\n\nSHOW PAGE: index.html'; return
    if 'VERDICT' in p:
        yield 'think', 'Checking the game rules'
        yield 'read', 'index.html'; wait(.5)
        if 'gets the review' not in ask and 'Since your last review' not in p and 'QUICK' not in p:
            yield 'end', 'It plays well, and the picture looks right. One thing breaks the game:\n\n- When you press two keys quickly, the snake can turn back into itself, because `next` is compared with the old direction. Keep only the first turn of each step.\n\nVERDICT: CHANGES NEEDED'; return
        yield 'end', 'I read the change and followed two quick turns through it. The snake no longer runs into itself.\n\nVERDICT: APPROVED'; return
    if 'discussion' in p or 'says:' in p and 'Reply' in p:
        yield 'end', 'I would start with the **first minute**: show one finished example, then let people change it. That teaches more than a long guide.'; return
    if now and 'pointed at' in p:
        yield 'read', 'index.html'
        yield 'edit', ('index.html', 'padding: 13px 26px;', 'padding: 20px 44px;')
        yield 'end', 'The button is larger now.\n\nSHOW PAGE: index.html\n\nNEXT: Make the board larger too'; return
    if 'What is' in ask: yield 'end', 'It is a small game: the snake grows when it eats.'; return
    if 'HOSTILE' in ask: yield 'write', ('index.html', page('hostile.html')); yield 'end', 'Done.'; return
    text = page('snake.html')
    if 'BUGGY' in ask: text = text.replace('reset(); draw();\n</script>', 'reset(); draw();\nnope();\n</script>')
    if 'LONG' in ask: yield 'say', '\n\n'.join(f'Paragraph {i} with enough words in it to take up some room on the page.' for i in range(30))
    yield 'say', 'I will make it one page with a canvas, so you can open it with a double click.'
    yield 'write', ('index.html', text)
    if 'CLEAN' in ask and os.path.exists('old.txt'): os.remove('old.txt'); open('notes.txt', 'w').write('changed by the build')
    tail = f'\n\nYou also said: {heard()}' if heard() else ''
    yield 'end', 'I made the game in `index.html`.\n\n- You steer with the arrow keys\n- The snake gets faster as it grows\n- The best score stays on this PC' + tail + '\n\nSHOW PAGE: index.html\n\nNEXT: Add sound effects\nNEXT: Add a mode for two players\nNEXT: Let the snake go through the walls'

import ts from "typescript"

export interface Hit {
  file: string
  line: number
  text: string
}

const COLOUR = /#[0-9a-fA-F]{3,8}\b|\b(?:rgb|rgba|hsl|hsla|oklch)\(/g

function stripComments(source: string): string {
  return source.replace(/\/\*[\s\S]*?\*\//g, (m) => m.replace(/[^\n]/g, " ")).replace(/(^|[^:"'`])\/\/.*$/gm, (m, lead: string) => lead + " ".repeat(m.length - lead.length))
}

export function colourHits(file: string, source: string): Hit[] {
  const hits: Hit[] = []
  stripComments(source)
    .split("\n")
    .forEach((line, i) => {
      for (const m of line.matchAll(COLOUR)) hits.push({ file, line: i + 1, text: m[0] })
    })
  return hits
}

const TEXT_PROPS = new Set(["title", "description", "label", "caption", "hint", "note"])

// Text inside these renders in a tip or a dialog body, where the copy budget does not apply.
function exempt(tag: string): boolean {
  return tag === "InfoTip" || tag.startsWith("Dialog") || tag.startsWith("AlertDialog") || tag.startsWith("Sheet")
}

function tagName(node: ts.JsxElement | ts.JsxSelfClosingElement): string {
  const name = ts.isJsxElement(node) ? node.openingElement.tagName : node.tagName
  return name.getText()
}

const CHOICES = new Set([ts.SyntaxKind.AmpersandAmpersandToken, ts.SyntaxKind.BarBarToken, ts.SyntaxKind.QuestionQuestionToken])

// staticTexts are the texts an expression can show: a literal's, each of those
// a condition chooses from, and a template literal's static parts joined, each
// part that is chosen as its longest. Anything computed has none.
function staticTexts(expr: ts.Expression | undefined): string[] {
  if (expr === undefined) return []
  if (ts.isStringLiteral(expr) || ts.isNoSubstitutionTemplateLiteral(expr)) return [expr.text]
  if (ts.isParenthesizedExpression(expr)) return staticTexts(expr.expression)
  if (ts.isConditionalExpression(expr)) return [...staticTexts(expr.whenTrue), ...staticTexts(expr.whenFalse)]
  if (ts.isBinaryExpression(expr) && CHOICES.has(expr.operatorToken.kind)) return [...staticTexts(expr.left), ...staticTexts(expr.right)]
  if (ts.isTemplateExpression(expr)) {
    const longest = (e: ts.Expression) => staticTexts(e).reduce((a, b) => (b.length > a.length ? b : a), "")
    return [expr.head.text + expr.templateSpans.map((s) => longest(s.expression) + s.literal.text).join("")]
  }
  return []
}

// loadingButtons are the buttons with the kit's loading, which disables them and
// so drops the keyboard focus; BusyButton is the one to use.
export function loadingButtons(file: string, source: string): Hit[] {
  const sf = ts.createSourceFile(file, source, ts.ScriptTarget.Latest, true, ts.ScriptKind.TSX)
  const hits: Hit[] = []
  const visit = (node: ts.Node): void => {
    if (ts.isJsxAttribute(node) && node.name.getText() === "loading" && node.parent.parent.tagName.getText() === "Button") {
      hits.push({ file, line: sf.getLineAndCharacterOfPosition(node.getStart()).line + 1, text: node.getText() })
    }
    ts.forEachChild(node, visit)
  }
  visit(sf)
  return hits
}

export function longTexts(file: string, source: string, max: number): Hit[] {
  const sf = ts.createSourceFile(file, source, ts.ScriptTarget.Latest, true, ts.ScriptKind.TSX)
  const hits: Hit[] = []
  const add = (node: ts.Node, text: string) => {
    const t = text.replace(/&[a-z]+;/g, "'").replace(/\s+/g, " ").trim()
    if (t.length > max) hits.push({ file, line: sf.getLineAndCharacterOfPosition(node.getStart()).line + 1, text: t })
  }
  const visit = (node: ts.Node): void => {
    if ((ts.isJsxElement(node) || ts.isJsxSelfClosingElement(node)) && exempt(tagName(node))) return
    if (ts.isJsxText(node)) add(node, node.text)
    else if (ts.isJsxExpression(node) && (ts.isJsxElement(node.parent) || ts.isJsxFragment(node.parent))) {
      for (const text of staticTexts(node.expression)) add(node, text)
    } else if (ts.isJsxAttribute(node) && TEXT_PROPS.has(node.name.getText()) && node.initializer !== undefined) {
      const init = node.initializer
      const texts = ts.isStringLiteral(init) ? [init.text] : ts.isJsxExpression(init) ? staticTexts(init.expression) : []
      for (const text of texts) add(node, text)
    }
    ts.forEachChild(node, visit)
  }
  visit(sf)
  return hits
}

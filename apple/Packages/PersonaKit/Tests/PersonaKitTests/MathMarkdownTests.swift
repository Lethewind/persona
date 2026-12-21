import Foundation
import Testing
@testable import PersonaKit

struct MathMarkdownTests {
    @Test func displayBlocksBecomeMathFences() {
        #expect(MathMarkdown.rewrite("前\n$$\na^2 + b^2 = c^2\n$$\n后") == "前\n```math\na^2 + b^2 = c^2\n```\n后")
        #expect(MathMarkdown.rewrite("\\[\n\\int_0^1 x\\,dx\n\\]") == "```math\n\\int_0^1 x\\,dx\n```")
        #expect(MathMarkdown.rewrite("$$E = mc^2$$") == "```math\nE = mc^2\n```")
        #expect(MathMarkdown.rewrite("  $x^2$  ") == "```math\nx^2\n```") // a line that is one formula
    }

    @Test func inlineFormulasBecomeImages() {
        let out = MathMarkdown.rewrite("面积是 $\\pi r^2$，周长 \\(2\\pi r\\)。")
        #expect(out == "面积是 ![\\pi r^2](\(MathMarkdown.url("\\pi r^2")))，周长 ![2\\pi r](\(MathMarkdown.url("2\\pi r")))。")
        let url = URL(string: MathMarkdown.url("\\frac{a}{b} [x]"))!
        #expect(MathMarkdown.tex(url) == "\\frac{a}{b} [x]")
        #expect(MathMarkdown.rewrite("集合 $[0, 1]$ 上").contains("![(0, 1)]("))
    }

    @Test func dollarsThatAreMoney() {
        for text in ["花了 $5 和 $10", "$5-$10 之间", "价格 $ 5 $", "转义 \\$x\\$ 不算", "a $ b", "大约 $10 一个月：$ 左右"] {
            #expect(MathMarkdown.rewrite(text) == text, "\(text)")
        }
    }

    @Test func moneyThenAFormula() {
        let out = MathMarkdown.rewrite("大约 $10 一个月，公式是 $x^2$。")
        #expect(out == "大约 $10 一个月，公式是 ![x^2](\(MathMarkdown.url("x^2")))。")
        #expect(MathMarkdown.rewrite("单位 $\\text{米}$ 可以").contains("persona-math:"))
    }

    @Test func codeIsLeftAlone() {
        let md = "用 `$x$` 写公式\n```\n$$\nnot math\n$$\n```\n    $y$ 缩进的代码"
        #expect(MathMarkdown.rewrite(md) == md)
        #expect(MathMarkdown.rewrite("没有公式的文字") == "没有公式的文字")
    }

    @Test func unclosedBlockStaysAsItWas() {
        #expect(MathMarkdown.rewrite("$$\na + b\n还没写完") == "$$\na + b\n还没写完")
    }

    // #36113: MarkdownUI drops an inline image inside bold, italics, strikethrough or a link; the formula comes out of it.
    private func img(_ tex: String) -> String { "![\(tex)](\(MathMarkdown.url(tex)))" }

    @Test func formulasComeOutOfBoldItalicsStrikethroughAndLinks() {
        #expect(MathMarkdown.rewrite("**粗体里的 $L_i$** 和") == "**粗体里的** \(img("L_i")) 和")
        #expect(MathMarkdown.rewrite("**a $x$ b**") == "**a** \(img("x")) **b**")
        #expect(MathMarkdown.rewrite("写法：*斜体里的 $x_i^2$*、") == "写法：*斜体里的* \(img("x_i^2"))、")
        #expect(MathMarkdown.rewrite("_italic $x$_ end") == "_italic_ \(img("x")) end")
        #expect(MathMarkdown.rewrite("~~删除线里的 $K$~~、") == "~~删除线里的~~ \(img("K"))、")
        #expect(MathMarkdown.rewrite("[链接里的 $B_{kv}$](https://example.com/budget)、")
                == "[链接里的](https://example.com/budget) \(img("B_{kv}"))、")
        #expect(MathMarkdown.rewrite("**$\\frac{a}{b}$** 单独加粗") == "\(img("\\frac{a}{b}")) 单独加粗")
        #expect(MathMarkdown.rewrite("**$a$ 和 $b$**") == "\(img("a")) **和** \(img("b"))")
    }

    @Test func liftedFormulasAreAtTheTopLevelAndTheWordsKeepTheirStyle() throws {
        let lines = ["**a *b $x$ c* d**", "***粗斜体 $x$ 里***", "**加粗 [链接 $x$ 里](https://example.com) 外**",
                     "- **列表项 $L_i$**：说明", "前 ~~删 **粗 $K$** 线~~ 后", "**粗体里的 \\(B_{kv}\\)** 和"]
        for line in lines {
            let parsed = try AttributedString(markdown: MathMarkdown.rewrite(line),
                                              options: .init(interpretedSyntax: .inlineOnlyPreservingWhitespace))
            var formulas = 0
            for run in parsed.runs {
                let text = String(parsed[run.range].characters)
                if run.imageURL?.scheme == MathMarkdown.scheme {
                    formulas += 1
                    #expect(run.inlinePresentationIntent?.isDisjoint(with: [.emphasized, .stronglyEmphasized, .strikethrough]) ?? true,
                            "\(line): the formula is still in \(String(describing: run.inlinePresentationIntent))")
                    #expect(run.link == nil, "\(line): the formula is still in a link")
                } else {
                    #expect(!text.contains("*") && !text.contains("~~"), "\(line): a delimiter shows as text: \(text)")
                }
            }
            #expect(formulas == 1, "\(line)")
        }
        // The words around the formula keep their styles.
        let parsed = try AttributedString(markdown: MathMarkdown.rewrite("**a *b $x$ c* d**"),
                                          options: .init(interpretedSyntax: .inlineOnlyPreservingWhitespace))
        let styled = parsed.runs.filter { $0.imageURL == nil }.map { (String(parsed[$0.range].characters), $0.inlinePresentationIntent ?? []) }
        #expect(styled.contains { $0.0.contains("a") && $0.1.contains(.stronglyEmphasized) })
        #expect(styled.contains { $0.0.contains("b") && $0.1.isSuperset(of: [.stronglyEmphasized, .emphasized]) })
        #expect(styled.contains { $0.0.contains("c") && $0.1.isSuperset(of: [.stronglyEmphasized, .emphasized]) })
        #expect(styled.contains { $0.0.contains("d") && $0.1.contains(.stronglyEmphasized) })
    }

    @Test func spansWithoutAFormulaAndWhatIsNoSpanStayAsWritten() {
        for (line, formula) in [("**粗** 和 $x$", "x"), ("* 列表 $x$", "x"), ("`**$y$**` 和 $x$", "x"), ("\\*\\*不是粗体 $x$\\*\\*", "x"),
                                ("![图 $x$](a.png) 和 $x$", "x"), ("a * b $x$ c * d", "x"), ("$a_1$ 和 _b_ 和", "a_1")] {
            #expect(MathMarkdown.rewrite(line) == line.replacingOccurrences(of: "$\(formula)$", with: img(formula)), "\(line)")
        }
        #expect(MathMarkdown.rewrite("花了 **$5 和 $10**") == "花了 **$5 和 $10**")
    }

}

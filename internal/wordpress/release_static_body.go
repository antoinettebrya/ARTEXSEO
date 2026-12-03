package wordpress

import (
	"encoding/json"
	"strings"

	"golang.org/x/net/html"
)

// Capture the visible structure of supported preserved Gutenberg blocks.
// WordPress may add layout classes and image loading attributes on render.
func releaseStaticBodyBlock(root *html.Node) (string, bool) {
	return releaseStaticBodyBlockVersion(root, false)
}

func releaseStaticBodyBlockVersion(root *html.Node, repair bool) (string, bool) {
	var projection []string
	images, items := 0, 0
	var walk func(*html.Node) bool
	walk = func(n *html.Node) bool {
		switch n.Type {
		case html.TextNode:
			if text := strings.Join(strings.Fields(n.Data), " "); text != "" {
				projection = append(projection, "text:"+text)
			}
			return true
		case html.CommentNode:
			return true
		case html.ElementNode:
			if releaseHidden(n) {
				return true
			}
		default:
			return false
		}
		projection = append(projection, "open:"+n.Data)
		switch n.Data {
		case "img":
			src := releaseAttr(n, "src")
			if root.Data != "figure" || src == "" {
				return false
			}
			images++
			projection = append(projection, "src:"+src, "alt:"+releaseAttr(n, "alt"))
			if repair {
				for _, attr := range n.Attr {
					if attr.Key == "alt" && attr.Namespace == "" {
						projection = append(projection, "declared-alt")
						break
					}
				}
			}
		case "li":
			items++
			projection = append(projection, "value:"+releaseAttr(n, "value"))
		case "ol":
			projection = append(projection, "start:"+releaseAttr(n, "start"), "type:"+releaseAttr(n, "type"))
			for _, attr := range n.Attr {
				if attr.Key == "reversed" && attr.Namespace == "" {
					projection = append(projection, "reversed")
				}
			}
		case "a":
			projection = append(projection, "href:"+releaseAttr(n, "href"))
		case "p", "h1", "h2", "h3", "h4", "h5", "h6":
			if n != root || !repair && n.Data != "p" && n.Data != "h2" && n.Data != "h3" {
				return false
			}
		case "ul", "figure", "figcaption", "hr", "em", "strong", "b", "i", "span", "br":
		default:
			return false
		}
		for child := n.FirstChild; child != nil; child = child.NextSibling {
			if !walk(child) {
				return false
			}
		}
		projection = append(projection, "close:"+n.Data)
		return true
	}
	if !walk(root) || root.Data == "figure" && images != 1 || (root.Data == "ul" || root.Data == "ol") && items == 0 {
		return "", false
	}
	data, _ := json.Marshal(projection)
	return "static:" + Hash(data), true
}

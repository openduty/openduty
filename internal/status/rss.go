package status

import (
	"encoding/xml"

	"html"
	"slices"
	"time"
)

type rssItem struct {
	Title       string `xml:"title"`
	Description string `xml:"description"`
	Date        string `xml:"pubDate"`
	GUID        struct {
		IsLink string `xml:"isPermaLink,attr"`
		ID     string `xml:",chardata"`
	} `xml:"guid"`
}

type rssFeed struct {
	XMLName     xml.Name  `xml:"rss"`
	Version     string    `xml:"version,attr"`
	Title       string    `xml:"channel>title"`
	Link        string    `xml:"channel>link"`
	Description string    `xml:"channel>description"`
	Items       []rssItem `xml:"channel>item"`
}

// Only public page content enters RSS. Stage changes produce new items.
func rss(p Page, link, key string) ([]byte, bool) {
	title := p.Title
	if key != "" {
		index := slices.IndexFunc(p.Components, func(c Component) bool { return c.Key == key })
		if index < 0 {
			return nil, false
		}
		title += " — " + p.Components[index].Name
	}
	feed := rssFeed{Version: "2.0", Title: title, Link: link, Description: "Status updates for " + title}
	for _, post := range p.Posts {
		if key != "" && len(post.Components) > 0 && !slices.Contains(post.Components, key) {
			continue
		}
		item := rssItem{Title: post.Title + " (" + post.State + ")", Description: html.EscapeString(post.Body), Date: post.StartedAt.UTC().Format(time.RFC1123Z)}
		item.GUID.IsLink = "false"
		item.GUID.ID = "urn:uuid:" + post.Batch
		feed.Items = append(feed.Items, item)
	}
	body, err := xml.Marshal(feed)
	return append([]byte(xml.Header), body...), err == nil
}

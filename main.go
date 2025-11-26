package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/chromedp/chromedp"
	"golang.org/x/net/html"
)

func getContent(url string) io.ReadCloser {
	resp, err := http.Get(url)
	if err != nil {
		if resp != nil {
			log.Fatal(err)
		} else {
			fmt.Printf("\nlink timed out: %s\n", err)
			return nil
		}
	}
	return resp.Body
}

func closePopup() chromedp.ActionFunc {
	return func(ctx context.Context) error {
		log.Println("Attempting to close popup...")

		_ = chromedp.Run(ctx,
			chromedp.Click(`button[data-tracking-control-name="public_jobs_contextual-sign-in-modal_modal_dismiss"]`, chromedp.ByQuery),
		)

		chromedp.Sleep(1 * time.Second)

		log.Println("Popup handling complete")
		return nil
	}
}

func getJobContent(link string) string {
	var jobInfo string

	opts := append(chromedp.DefaultExecAllocatorOptions[:],
		chromedp.Flag("disable-blink-features", "AutomationControlled"),
		chromedp.WindowSize(1920, 1080),
	)

	allocCtx, cancel := chromedp.NewExecAllocator(context.Background(), opts...)
	defer cancel()

	ctx, cancel := chromedp.NewContext(allocCtx, chromedp.WithLogf(log.Printf))
	defer cancel()

	ctx, cancel = context.WithTimeout(ctx, 90*time.Second)
	defer cancel()

	log.Println("Navigating to:", link)

	err := chromedp.Run(ctx,
		chromedp.Navigate(link),

		chromedp.Sleep(3*time.Second),

		closePopup(),

		chromedp.Sleep(1*time.Second),

		chromedp.ActionFunc(func(ctx context.Context) error {
			log.Println("Refreshing page...")
			return nil
		}),
		chromedp.Reload(),

		chromedp.Sleep(3*time.Second),
	)

	if err != nil {
		log.Printf("Navigation error: %v", err)
		return ""
	}

	log.Println("Waiting for job description...")
	err = chromedp.Run(ctx,
		chromedp.WaitVisible(`.show-more-less-html__markup`, chromedp.ByQuery),
	)

	if err != nil {
		log.Printf("Could not find job description element: %v", err)

		var pageHTML string
		chromedp.Run(ctx,
			chromedp.OuterHTML("body", &pageHTML),
		)
		log.Println("Page body exists, but job description div not found")
		return ""
	}

	log.Println("Checking for 'Show more' button...")
	_ = chromedp.Run(ctx,
		chromedp.Click(`button.show-more-less-html__button--more`, chromedp.ByQuery),
		chromedp.Sleep(1*time.Second),
	)

	err = chromedp.Run(ctx,
		chromedp.Text(`.show-more-less-html__markup`, &jobInfo, chromedp.ByQuery),
	)

	if err != nil {
		log.Printf("Error extracting job description: %v", err)
		return ""
	}

	log.Printf("Successfully extracted job info (%d characters)", len(jobInfo))
	return jobInfo
}

func retrieveJobInfo(jobId int) string {
	jobLink := fmt.Sprintf("https://www.linkedin.com/jobs/view/%d/", jobId)
	log.Println("Retrieving job info for ID:", jobId)

	jobContent := getJobContent(jobLink)

	if jobContent == "" {
		log.Println("No job content found")
		return "NO INFORMATION FOUND"
	}

	return jobContent
}

func searchJobsId(homepageLink string) []string {
	log.Println("Searching for job IDs on:", homepageLink)
	body := getContent(homepageLink)
	if body == nil {
		return []string{}
	}
	defer body.Close()

	z := html.NewTokenizer(body)
	var foundJobIds []string

	for {
		tt := z.Next()

		switch tt {
		case html.ErrorToken:
			if z.Err() == io.EOF {
				log.Printf("Found %d job IDs", len(foundJobIds))
				return foundJobIds
			}
			log.Printf("HTML parsing error: %v", z.Err())
			return foundJobIds

		case html.StartTagToken:
			tn, _ := z.TagName()
			if string(tn) == "div" {
				for {
					key, val, more := z.TagAttr()

					if string(key) == "data-job-id" {
						jobId := string(val)
						foundJobIds = append(foundJobIds, jobId)
						log.Printf("Found job ID (data-job-id): %s", jobId)
					}

					if string(key) == "data-entity-urn" {
						valString := strings.Split(string(val), ":")
						if len(valString) > 0 {
							jobId := valString[len(valString)-1]
							foundJobIds = append(foundJobIds, jobId)
							log.Printf("Found job ID (data-entity-urn): %s", jobId)
						}
					}

					if !more {
						break
					}
				}
			}
		}
	}
}

func main() {
	log.Println("Starting LinkedIn job scraper...")

	jobIds := searchJobsId("https://www.linkedin.com/jobs/search/?currentJobId=4103513398&distance=25&f_E=1%2C2&f_TPR=r604800&geoId=91000000&keywords=software%20engineer&origin=JOB_SEARCH_PAGE_JOB_FILTER&refresh=true")

	if len(jobIds) == 0 {
		log.Println("No job IDs found. The page might require JavaScript rendering.")
		log.Println("Trying direct job scraping with a known job ID...")
		return
	}

	log.Printf("Found %d job IDs, retrieving first job info...", len(jobIds))

	var m sync.Map
	if len(jobIds) > 0 {
		var wg sync.WaitGroup

		sem := make(chan struct{}, 5)

		for i := 0; i < len(jobIds); i++ {
			wg.Add(1)

			sem <- struct{}{}

			go func(jobIdStr string) {
				defer wg.Done()
				defer func() { <-sem }()

				jobIdInt, err := strconv.Atoi(jobIdStr)
				if err != nil {
					log.Printf("Error converting job ID to int: %v", err)
					return
				}

				jobInfo := retrieveJobInfo(jobIdInt)
				data, err := os.ReadFile("cv.txt")
				if err != nil {
					panic(err)
				}

				profile := string(data)
				client := NewGeminiClient(os.Getenv("GEMINI_API_KEY"))
				cv, err := client.GenerateCV(jobInfo, profile)
				if err != nil {
					fmt.Printf("Error generating CV: %v\n", err)
					return
				}
				m.Store(jobIdInt, cv)

			}(jobIds[i])
		}

		wg.Wait()

		result := make(map[int]string)
		m.Range(func(key, value any) bool {
			k := key.(int)
			v := value.(string)
			v = strings.ReplaceAll(v, `\n`, "\n")
			result[k] = strings.ReplaceAll(v, `*`, "")
			return true
		})

		jsonData, err := json.MarshalIndent(result, "", "  ")
		if err != nil {
			log.Fatalf("Error marshalling JSON: %v", err)
		}

		fileName := "job_info.json"
		err = os.WriteFile(fileName, jsonData, 0644)
		if err != nil {
			log.Fatalf("Error writing JSON to file: %v", err)
		}

		log.Printf("Job info exported to %s", fileName)

	}

}

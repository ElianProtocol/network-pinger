package main

import (
	"fmt"
	"net/http"
	"os"
	"time"
)

func checkSite(url string) string {

	client := http.Client{
		Timeout: 3 * time.Second,
	}

	startTime := time.Now()
	resp, err := client.Get(url)

	if err != nil {
		return fmt.Sprintf("[%s] Ошибка: %v\n", url, err)
	}
	defer resp.Body.Close()

	duration := time.Since(startTime)
	return fmt.Sprintf("[%s] Живой (Статус: %d, Ответ за: %v)", url, resp.StatusCode, duration)
}

func main() {

	sites := []string{
		"https://google.com",
		"https://github.com",
		"https://habr.com",
		"https://this-site-should-fail-test.org",
	}
	fmt.Println("Запуск последовательной проверки сайтов...")


	file, err := os.OpenFile("pinger_sync.log", os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0644)
	if err != nil {
		fmt.Println("Ошибка открытия файла:", err)
		return
	}
	defer file.Close()

	for _, site := range sites {
		fmt.Printf("Проверяю %s...", site)

		result := checkSite(site)

		fmt.Println("Готово!")

		_, _ = file.WriteString(result + "\n")
	}
	fmt.Println("Все сайты проверены. Результаты сохранены в pinger_sync.log")
}



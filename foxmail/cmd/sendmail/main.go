package main

import (
	"bufio"
	"bytes"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"strings"

	smtp "github.com/FoxDenHome/core/foxmail/internal/gosmtp"
)

var CRLF = []byte{'\r', '\n'}

func extractAddr(emailStr string) string {
	addrStart := strings.IndexByte(emailStr, '<')
	if addrStart < 0 {
		return emailStr
	}
	addrEnd := strings.LastIndexByte(emailStr, '>')
	if addrEnd < 0 {
		return emailStr
	}
	return emailStr[addrStart+1 : addrEnd]
}

func extractMultiAddr(emailsStr string) []string {
	emailSplit := strings.Split(emailsStr, ";")
	emailsList := make([]string, 0, len(emailSplit))
	for _, emailStr := range emailSplit {
		emailsList = append(emailsList, extractAddr(emailStr))
	}
	return emailsList
}

func main() {
	serverAddr := os.Getenv("FOXMAIL_DEFAULT_SERVER")
	if serverAddr == "" {
		serverAddr = "127.0.0.1:2525"
	}

	ignoreDotsPtr := flag.Bool("i", false, "Ignore lone dots")
	ignoreDotsPtr2 := flag.Bool("io", false, "Ignore lone dots also")
	_ = flag.Bool("o", false, "Ignored")

	stdinIsBodyPtr := flag.Bool("stdin-is-body", false, "Set stdin to be the body, not the whole E-Mail")
	toFromHeadersPtr := flag.Bool("t", false, "Infer To from headers")

	fromPtr := flag.String("f", "", "Explicit from")
	subjectPtr := flag.String("s", "", "Explicit subject")

	flag.Parse()

	var body []byte
	var headers map[string]string
	var err error
	if *stdinIsBodyPtr {
		var bodyBuf bytes.Buffer
		bodyBuf.Write(CRLF)
		_, err = io.Copy(&bodyBuf, os.Stdin)
		body = bodyBuf.Bytes()
	} else {
		body, headers, err = readMail(*ignoreDotsPtr || *ignoreDotsPtr2)
	}
	if err != nil {
		log.Fatalf("Could not read E-Mail: %v", err)
	}

	from := *fromPtr
	if from == "" {
		from = extractAddr(headers["from"])
	} else if _, ok := headers["from"]; !ok {
		body = append([]byte(fmt.Sprintf("From: %s\r\n", from)), body...)
	}

	var toAddrs []string
	if *toFromHeadersPtr {
		toAddrs = extractMultiAddr(headers["to"])
	} else {
		toAddrs = flag.Args()
		if _, ok := headers["to"]; !ok {
			body = append([]byte(fmt.Sprintf("To: %s\r\n", strings.Join(toAddrs, ";\r\n\t"))), body...)
		}
	}

	subject := *subjectPtr
	if _, ok := headers["subject"]; !ok && subject != "" {
		body = append([]byte(fmt.Sprintf("Subject: %s\r\n", subject)), body...)
	}

	if from == "" {
		log.Fatal("No from address")
	}

	if len(toAddrs) < 1 {
		log.Fatal("No to addresses")
	}

	hadErrors := false
	for _, to := range toAddrs {
		clt, err := smtp.Dial(serverAddr)
		if err != nil {
			log.Printf("error in Dial to %s via %s: %v", to, serverAddr, err)
			hadErrors = true
			continue
		}

		err = clt.SendMail(from, []string{to}, bytes.NewReader(body))
		_ = clt.Close()
		if err != nil {
			log.Printf("error in SendMail to %s via %s: %v", to, serverAddr, err)
			hadErrors = true
		}
	}

	if hadErrors {
		os.Exit(1)
	}
}

func readMail(ignoreDots bool) ([]byte, map[string]string, error) {
	var err error
	var buf bytes.Buffer
	inHeaders := true
	var curHdrName, curHdrValue string
	headers := make(map[string]string)
	scanner := bufio.NewScanner(os.Stdin)

	for scanner.Scan() {
		line := scanner.Bytes()
		if !ignoreDots && len(line) > 0 && line[0] == '.' {
			if len(line) == 1 {
				break
			} else if len(line) > 1 && line[1] == '.' {
				line = line[1:]
			}
		}

		if inHeaders {
			if len(line) == 0 {
				if curHdrName != "" {
					headers[curHdrName] = curHdrValue
				}
				inHeaders = false
			} else if line[0] == ' ' || line[0] == '\t' {
				if curHdrName == "" {
					return nil, nil, errors.New("header continuation without header")
				}
				curHdrValue += strings.TrimSpace(string(line))
			} else {
				if curHdrName != "" {
					headers[curHdrName] = curHdrValue
				}
				lSplit := strings.SplitN(string(line), ":", 2)
				if len(lSplit) != 2 {
					return nil, nil, errors.New("header without value")
				}
				curHdrName = strings.ToLower(strings.TrimSpace(lSplit[0]))
				curHdrValue = strings.TrimSpace(lSplit[1])
			}
		}

		_, err = buf.Write(line)
		if err != nil {
			return nil, nil, err
		}
		_, err = buf.Write(CRLF)
		if err != nil {
			return nil, nil, err
		}
	}
	err = scanner.Err()
	if err != nil {
		return nil, nil, err
	}
	return buf.Bytes(), headers, nil
}

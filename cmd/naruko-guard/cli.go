package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"

	"github.com/mizutani-kikaku/naruko-guard/internal/api"
)

type cliClient struct {
	baseURL string
	token   string
}

func (c *cliClient) mount(serial string) error {
	body, _ := json.Marshal(map[string]string{"disk": serial})
	resp, err := c.doRequest("POST", "/api/v1/mount", body)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	return c.checkResponse(resp)
}

func (c *cliClient) unmount(serial string) error {
	body, _ := json.Marshal(map[string]string{"disk": serial})
	resp, err := c.doRequest("POST", "/api/v1/unmount", body)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	return c.checkResponse(resp)
}

func (c *cliClient) status() (*api.StatusResponse, error) {
	resp, err := c.doRequest("GET", "/api/v1/status", nil)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if err := c.checkResponse(resp); err != nil {
		return nil, err
	}

	var result api.StatusResponse
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return nil, fmt.Errorf("failed to decode response: %w", err)
	}
	return &result, nil
}

func (c *cliClient) resetAlert() error {
	resp, err := c.doRequest("POST", "/api/v1/reset-alert", nil)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	return c.checkResponse(resp)
}

func (c *cliClient) diskStatus(serial string) (*api.DiskStatus, error) {
	resp, err := c.doRequest("GET", "/api/v1/status/"+serial, nil)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if err := c.checkResponse(resp); err != nil {
		return nil, err
	}

	var result api.DiskStatus
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return nil, fmt.Errorf("failed to decode response: %w", err)
	}
	return &result, nil
}

func (c *cliClient) doRequest(method, path string, body []byte) (*http.Response, error) {
	var bodyReader io.Reader
	if body != nil {
		bodyReader = bytes.NewReader(body)
	}

	req, err := http.NewRequest(method, c.baseURL+path, bodyReader)
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("daemon not running or unreachable: %w", err)
	}
	return resp, nil
}

func (c *cliClient) checkResponse(resp *http.Response) error {
	if resp.StatusCode >= 400 {
		body, _ := io.ReadAll(resp.Body)
		var errResp map[string]string
		if json.Unmarshal(body, &errResp) == nil {
			if msg, ok := errResp["error"]; ok {
				return fmt.Errorf("%s", msg)
			}
		}
		return fmt.Errorf("server returned %d: %s", resp.StatusCode, string(body))
	}
	return nil
}

func printJSON(v any) {
	data, _ := json.MarshalIndent(v, "", "  ")
	fmt.Println(string(data))
}
